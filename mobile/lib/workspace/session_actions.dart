import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../app_state.dart';
import '../chat/transcript.dart' show agentLabel, chatWho;
import '../history/models.dart';
import '../l10n/l10n.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'models.dart';

/// 固定或取消固定一个 Agent 会话；对已休眠项取消固定会将其从工作区移除。
/// [ifNotParked] 为真时，若服务端在锁内发现目标已被另一端休眠，则拒绝顺手删除休眠记录。
Future<bool> pinSession(
  BuildContext context,
  PosseAppModel model,
  SessionTab tab, {
  required bool pinned,
  bool ifNotParked = false,
}) async {
  final l = context.l10n;
  final startRpc = model.rpc;
  if (startRpc == null) return false;
  try {
    await startRpc.call('terminal.pin', {
      'terminal': tab.terminalId,
      'pinned': pinned,
      if (ifNotParked) 'ifNotParked': true,
    });
  } catch (error) {
    if (context.mounted && identical(model.rpc, startRpc)) {
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(friendlyError(error, l))));
    }
    return false;
  }
  if (identical(model.rpc, startRpc)) {
    await model.refreshWorktrees();
  }
  return true;
}

/// 显式唤醒一个已固定休眠的 Agent 会话；成功刷新工作区列表并返回 null，失败返回可展示的错误文案。
Future<String?> resumeParkedSession(
  PosseAppModel model,
  SessionTab tab,
  AppLocalizations l,
) async {
  final rpc = model.rpc;
  if (rpc == null) return l.chatDisconnected;
  try {
    await rpc.call('terminal.resume', {'terminal': tab.terminalId});
  } catch (error) {
    return friendlyError(error, l);
  }
  await model.refreshWorktrees();
  return null;
}

/// 弹窗重命名一个会话或终端；传空串恢复默认名称。
Future<bool> renameSession(
  BuildContext context,
  PosseAppModel model,
  SessionTab tab,
) async {
  final startRpc = model.rpc;
  if (startRpc == null) return false;
  final next = await showPosseDialog<String>(
    context: context,
    builder: (_) => _RenameSessionDialog(tab: tab),
  );
  if (next == null || !context.mounted || !identical(model.rpc, startRpc)) {
    return false;
  }
  return _applySessionName(context, model, startRpc, tab, next.trim());
}

/// 清除用户自定义名称，恢复默认会话标题。
Future<bool> resetSessionName(
  BuildContext context,
  PosseAppModel model,
  SessionTab tab,
) async {
  final startRpc = model.rpc;
  if (startRpc == null) return false;
  return _applySessionName(context, model, startRpc, tab, '');
}

Future<bool> _applySessionName(
  BuildContext context,
  PosseAppModel model,
  Object startRpc,
  SessionTab tab,
  String name,
) async {
  final l = context.l10n;
  final rpc = model.rpc;
  if (rpc == null || !identical(rpc, startRpc)) return false;
  try {
    await rpc.call('terminal.rename', {
      'terminal': tab.terminalId,
      'name': name,
    });
  } catch (error) {
    if (context.mounted && identical(model.rpc, startRpc)) {
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(friendlyError(error, l))));
    }
    return false;
  }
  if (identical(model.rpc, startRpc)) {
    await model.refreshWorktrees();
  }
  return true;
}

/// 原地快速重启会话：以同一终端 ID 重启进程并续接原会话。
Future<bool> restartSession(
  BuildContext context,
  PosseAppModel model,
  SessionTab tab,
) async {
  if (tab.parked) return false;
  final startRpc = model.rpc;
  if (startRpc == null) return false;
  if (!model.beginRestart(tab.terminalId)) return false;
  final l = context.l10n;
  try {
    await startRpc.call(
      'terminal.restart',
      {'terminal': tab.terminalId},
      timeout: const Duration(seconds: 20),
    );
  } catch (error) {
    if (context.mounted && identical(model.rpc, startRpc)) {
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(friendlyError(error, l))));
    }
    return false;
  } finally {
    model.endRestart(tab.terminalId);
  }
  if (identical(model.rpc, startRpc)) {
    await model.refreshWorktrees();
  }
  if (context.mounted && identical(model.rpc, startRpc)) {
    ScaffoldMessenger.of(context)
      ..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(content: Text(l.sessionRestarted)));
  }
  return true;
}

/// 确认后关闭一个会话或终端，返回是否关掉了。未固定的 Agent 会话在服务端支持时额外提供「固定并关闭」选项。
Future<bool> closeSession(
  BuildContext context,
  PosseAppModel model,
  SessionTab tab,
) async {
  // 普通关闭绝不删除已休眠的固定会话，避免重复关闭或旧页面误删记录。
  if (tab.parked) {
    return false;
  }
  // 弹窗前捕获当前连接，确认期间若已切换电脑或重连换连接则拒绝发送，防止误关新主机上的终端。
  final startRpc = model.rpc;
  if (startRpc == null) return false;
  final l = context.l10n;
  final who = tab.agent == null ? null : chatWho(l, 'assistant', tab.agent);
  final bool pinBeforeClose;
  if (who != null && !tab.pinned && model.supportsPin) {
    final choice = await showPosseConfirmChoice(
      context,
      title: l.sessionCloseSessionConfirm,
      body: l.sessionClosePinOfferBody(who),
      confirm: l.commonClose,
      secondary: l.sessionPinAndClose,
      tone: ConfirmTone.danger,
    );
    if (choice == ConfirmChoice.cancel) return false;
    pinBeforeClose = choice == ConfirmChoice.secondary;
  } else {
    final ok = await showPosseConfirm(
      context,
      title: who == null
          ? l.sessionCloseTerminalConfirm
          : l.sessionCloseSessionConfirm,
      body: who == null
          ? l.sessionCloseTerminalBody(cleanTitle(tab.title))
          : (tab.pinned
                ? l.sessionClosePinnedBody(who)
                : l.sessionCloseSessionBody(who)),
      confirm: l.commonClose,
      tone: ConfirmTone.danger,
    );
    if (!ok) return false;
    pinBeforeClose = false;
  }
  if (!identical(model.rpc, startRpc)) return false;
  try {
    await startRpc.call(
      pinBeforeClose ? 'terminal.park' : 'terminal.close',
      {'terminal': tab.terminalId},
    );
  } catch (error) {
    if (context.mounted && identical(model.rpc, startRpc)) {
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(friendlyError(error, l))));
    }
    return false;
  }
  if (identical(model.rpc, startRpc)) {
    await model.refreshWorktrees();
  }
  return true;
}

/// 生成贴给下一个 agent 的单行会话引用（同桌面端 tabRef）。
String formatSessionRef(AppLocalizations l, SessionTab tab) {
  final agent = tab.agent;
  final name = (agent == null || agent.isEmpty) ? '' : agentLabel(agent);
  final custom = tab.customName?.trim();
  final title = (custom != null && custom.isNotEmpty)
      ? custom
      : cleanTitle(tab.title).trim();
  final String label;
  if (name.isEmpty && title.isNotEmpty) {
    label = title;
  } else if (name.isEmpty) {
    label = l.sessionTerminal;
  } else if (title.isNotEmpty &&
      title.toLowerCase() != name.toLowerCase() &&
      title != 'Claude Code') {
    label = l.sessionRefNamed(name, title);
  } else {
    label = name;
  }
  final parts = <String>[
    l.sessionRefTerminal(tab.terminalId),
    if (tab.taskId != null && tab.taskId!.isNotEmpty)
      l.sessionRefTask(tab.taskId!),
    if (tab.sessionId != null && tab.sessionId!.isNotEmpty)
      l.sessionRefSession(tab.sessionId!),
  ];
  return l.sessionRefLine(label, parts.join(l.sessionRefSeparator));
}

String _shellQuote(String s) => "'${s.replaceAll("'", r"'\''")}'";

/// 判断路径是否为 Cursor IDE（state.vscdb）里的对话，与服务端 history.IsCursorIDEChat 一致。
bool isCursorIdeChatPath(String path) {
  if (path.isEmpty) return false;
  final normalized = path.replaceAll('\\', '/').replaceAll(RegExp(r'/+$'), '');
  final lastSlash = normalized.lastIndexOf('/');
  if (lastSlash <= 0 || lastSlash == normalized.length - 1) return false;
  final id = normalized.substring(lastSlash + 1);
  if (id.isEmpty || id == '.') return false;
  final dir = normalized.substring(0, lastSlash);
  return dir.endsWith('/Cursor/User/globalStorage/composer') ||
      dir == 'Cursor/User/globalStorage/composer';
}

/// 生成在 Posse 之外继续历史会话的 CLI 命令（同桌面端 resumeCommand）。
String? historyResumeCommand(HistorySession s) {
  if (s.id.isEmpty || isCursorIdeChatPath(s.path)) return null;
  final id = _shellQuote(s.id);
  final cmd = switch (s.agent) {
    'claude' => 'claude --resume $id',
    'codex' => 'codex resume $id',
    'grok' => 'grok --resume $id',
    'antigravity' => 'agy --conversation $id',
    'opencode' => 'opencode --session $id',
    _ => null,
  };
  if (cmd == null) return null;
  if (s.cwd.isNotEmpty) {
    return 'cd ${_shellQuote(s.cwd)} && $cmd';
  }
  return cmd;
}

/// 生成贴给下一个 agent 的历史会话交接信息（同桌面端 handoffText）。
String historyHandoffText(HistorySession s) {
  final buf = StringBuffer()..writeln('session: ${s.id}');
  if (s.cwd.isNotEmpty) {
    buf.writeln('directory: ${s.cwd}');
  }
  buf.writeln('posse history show ${s.id}');
  return buf.toString();
}

/// 复制文本到剪贴板并给出简短提示。
Future<void> copySessionText(BuildContext context, String text) async {
  await Clipboard.setData(ClipboardData(text: text));
  if (!context.mounted) return;
  ScaffoldMessenger.of(context)
    ..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(context.l10n.commonCopied)));
}

/// 执行 [showSessionMore] 返回的通用动作（复制、重命名、重启、固定、关闭）。
/// 返回 true 表示当前会话已关闭或已移除，详情页调用方应退出当前页。
Future<bool> handleSessionMoreAction(
  BuildContext context,
  PosseAppModel model,
  SessionTab tab,
  String action,
) async {
  switch (action) {
    case 'copySessionId':
      final sid = tab.sessionId;
      if (sid != null && sid.isNotEmpty) {
        await copySessionText(context, sid);
      }
      return false;
    case 'copyRef':
      await copySessionText(context, formatSessionRef(context.l10n, tab));
      return false;
    case 'copyTerminalId':
      await copySessionText(context, tab.terminalId);
      return false;
    case 'copyTaskId':
      final tid = tab.taskId;
      if (tid != null && tid.isNotEmpty) {
        await copySessionText(context, tid);
      }
      return false;
    case 'rename':
      await renameSession(context, model, tab);
      return false;
    case 'resetName':
      await resetSessionName(context, model, tab);
      return false;
    case 'restart':
      await restartSession(context, model, tab);
      return false;
    case 'pin':
      await pinSession(context, model, tab, pinned: true);
      return false;
    case 'unpin':
      if (tab.parked) {
        return pinSession(context, model, tab, pinned: false);
      }
      await pinSession(context, model, tab, pinned: false, ifNotParked: true);
      return false;
    case 'close':
      return closeSession(context, model, tab);
    default:
      return false;
  }
}

/// 会话页、终端页和首页侧滑的"更多"操作面板，与电脑端会话右键菜单对齐：
/// 视图切换与面板、固定/快速重启/重命名、复制会话与终端信息、关闭会话。
/// [switchLabel] 是切到另一种看法（对话或终端），为空不显示；[desk] 不为空时有"电脑布局"开关，
/// 拨动立刻生效、面板不收。[media] 时有"图片与视频"，[tools] 时有"技能与工具"。
/// 返回选中的操作，点外面收起时为 null。
Future<String?> showSessionMore(
  BuildContext context, {
  required SessionTab tab,
  String? switchLabel,
  ReiconData switchIcon = Reicons.swapHorizontal,
  bool? desk,
  ValueChanged<bool>? onDesk,
  bool media = false,
  bool tools = false,
  bool supportsPin = true,
  bool supportsRename = false,
  bool supportsRestart = false,
  bool showOpen = false,
  bool ended = false,
  bool restarting = false,
  String? resumeCommand,
}) {
  // 放在 builder 外面：拨开关会改设置、整个 App 重建，面板的 builder 跟着重跑，放在里面就被打回初值
  var on = desk ?? false;
  return showModalBottomSheet<String>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    constraints: BoxConstraints(
      maxHeight: MediaQuery.sizeOf(context).height * 0.85,
    ),
    builder: (sheet) {
      final c = PosseColors.of(sheet);
      final l = sheet.l10n;
      final bottom = MediaQuery.paddingOf(sheet).bottom;
      final sid = tab.sessionId;
      final hasSid = sid != null && sid.isNotEmpty;
      final tid = tab.taskId;
      final hasTid = tid != null && tid.isNotEmpty;
      final hasCustomName =
          tab.customName != null && tab.customName!.isNotEmpty;

      final viewRows = <Widget>[
        if (switchLabel != null)
          RowTile(
            chevron: false,
            leading: ReiconView(switchIcon, size: Ic.button, color: c.accent),
            title: Text(switchLabel),
            onTap: () => Navigator.of(sheet).pop('switch'),
          ),
        if (media)
          RowTile(
            chevron: false,
            leading: ReiconView(
              Reicons.photoLibrary,
              size: Ic.button,
              color: c.accent,
            ),
            title: Text(l.sessionMedia),
            onTap: () => Navigator.of(sheet).pop('media'),
          ),
        if (tools)
          RowTile(
            chevron: false,
            leading: ReiconView(
              Reicons.extension,
              size: Ic.button,
              color: c.accent,
            ),
            title: Text(l.sessionTools),
            onTap: () => Navigator.of(sheet).pop('tools'),
          ),
        if (desk != null)
          StatefulBuilder(
            builder: (context, setSheet) {
              void flip(bool value) {
                setSheet(() => on = value);
                onDesk?.call(value);
              }

              return RowTile(
                chevron: false,
                leading: ReiconView(
                  Reicons.desktop,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(l.sessionDeskLayout),
                subtitle: Text(l.sessionDeskLayoutNote),
                trailing: PosseSwitch(value: on, onChanged: flip),
                onTap: () => flip(!on),
              );
            },
          ),
      ];

      final liveWritable = !ended || tab.parked;
      final manageRows = <Widget>[
        if (liveWritable) ...[
          if (showOpen && tab.parked && supportsPin)
            RowTile(
              chevron: false,
              leading: ReiconView(
                Reicons.terminal,
                size: Ic.button,
                color: c.accent,
              ),
              title: Text(l.sessionOpen),
              onTap: () => Navigator.of(sheet).pop('open'),
            ),
          if ((tab.agent != null || tab.pinned) && !tab.parked && supportsPin)
            RowTile(
              chevron: false,
              leading: ReiconView(
                Reicons.pin,
                size: Ic.button,
                color: c.accent,
              ),
              title: Text(tab.pinned ? l.sessionUnpin : l.sessionPin),
              onTap: () =>
                  Navigator.of(sheet).pop(tab.pinned ? 'unpin' : 'pin'),
            ),
          if (!tab.parked && supportsRestart)
            RowTile(
              chevron: false,
              leading: ReiconView(
                Reicons.restart,
                size: Ic.button,
                color: restarting ? c.muted : c.accent,
              ),
              title: Text(
                l.sessionQuickRestart,
                style: restarting ? TextStyle(color: c.muted) : null,
              ),
              onTap: restarting
                  ? null
                  : () => Navigator.of(sheet).pop('restart'),
            ),
          if (supportsRename) ...[
            RowTile(
              chevron: false,
              leading: ReiconView(
                Reicons.edit,
                size: Ic.button,
                color: c.accent,
              ),
              title: Text(l.sessionRename),
              onTap: () => Navigator.of(sheet).pop('rename'),
            ),
            if (hasCustomName)
              RowTile(
                chevron: false,
                leading: ReiconView(
                  Reicons.refresh,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(l.sessionResetName),
                onTap: () => Navigator.of(sheet).pop('resetName'),
              ),
          ],
        ],
      ];

      final copyRows = <Widget>[
        if (hasSid)
          RowTile(
            chevron: false,
            leading: ReiconView(Reicons.copy, size: Ic.button, color: c.accent),
            title: Text(l.sessionCopySessionId),
            subtitle: Text(sid, style: mono(Fs.small, color: c.muted)),
            onTap: () => Navigator.of(sheet).pop('copySessionId'),
          ),
        RowTile(
          chevron: false,
          leading: ReiconView(Reicons.quote, size: Ic.button, color: c.accent),
          title: Text(l.sessionCopyRef),
          onTap: () => Navigator.of(sheet).pop('copyRef'),
        ),
        RowTile(
          chevron: false,
          leading: ReiconView(Reicons.copy, size: Ic.button, color: c.accent),
          title: Text(l.sessionCopyTerminalId),
          subtitle: Text(tab.terminalId, style: mono(Fs.small, color: c.muted)),
          onTap: () => Navigator.of(sheet).pop('copyTerminalId'),
        ),
        if (hasTid)
          RowTile(
            chevron: false,
            leading: ReiconView(Reicons.copy, size: Ic.button, color: c.accent),
            title: Text(l.sessionCopyTaskId),
            subtitle: Text(tid, style: mono(Fs.small, color: c.muted)),
            onTap: () => Navigator.of(sheet).pop('copyTaskId'),
          ),
        if (resumeCommand != null && resumeCommand.isNotEmpty)
          RowTile(
            chevron: false,
            leading: ReiconView(
              Reicons.terminal,
              size: Ic.button,
              color: c.accent,
            ),
            title: Text(l.historyCopyResumeCommand),
            onTap: () => Navigator.of(sheet).pop('copyResume'),
          ),
      ];

      final dangerRows = <Widget>[
        if (liveWritable) ...[
          if (tab.parked && supportsPin)
            RowTile(
              chevron: false,
              leading: ReiconView(
                Reicons.pin,
                size: Ic.button,
                color: c.danger,
              ),
              title: Text(l.sessionUnpin, style: TextStyle(color: c.danger)),
              onTap: () => Navigator.of(sheet).pop('unpin'),
            ),
          if (!tab.parked)
            RowTile(
              chevron: false,
              leading: ReiconView(
                Reicons.close,
                size: Ic.button,
                color: c.danger,
              ),
              title: Text(
                tab.agent == null
                    ? l.sessionCloseTerminal
                    : l.sessionCloseSession,
                style: TextStyle(color: c.danger),
              ),
              onTap: () => Navigator.of(sheet).pop('close'),
            ),
        ],
      ];

      final groups = <List<Widget>>[
        if (viewRows.isNotEmpty) viewRows,
        if (manageRows.isNotEmpty) manageRows,
        copyRows,
        if (dangerRows.isNotEmpty) dangerRows,
      ];

      return SingleChildScrollView(
        padding: EdgeInsets.only(bottom: bottom),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            for (var i = 0; i < groups.length; i++) ...[
              Section(
                inset: 48,
                margin: i + 1 == groups.length
                    ? const EdgeInsets.fromLTRB(16, 0, 16, 20)
                    : const EdgeInsets.fromLTRB(16, 0, 16, 12),
                children: groups[i],
              ),
            ],
          ],
        ),
      );
    },
  );
}

/// 历史会话详情页右上角的"更多"操作面板：复制会话 ID、恢复命令、交接信息。
Future<void> showHistoryMore(
  BuildContext context,
  HistorySession session,
) async {
  if (session.id.isEmpty) return;
  final resumeCmd = historyResumeCommand(session);
  final action = await showModalBottomSheet<String>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    constraints: BoxConstraints(
      maxHeight: MediaQuery.sizeOf(context).height * 0.85,
    ),
    builder: (sheet) {
      final c = PosseColors.of(sheet);
      final l = sheet.l10n;
      final bottom = MediaQuery.paddingOf(sheet).bottom;
      return SingleChildScrollView(
        padding: EdgeInsets.only(bottom: bottom),
        child: Section(
          inset: 48,
          children: [
            RowTile(
              chevron: false,
              leading: ReiconView(
                Reicons.copy,
                size: Ic.button,
                color: c.accent,
              ),
              title: Text(l.sessionCopySessionId),
              subtitle: Text(session.id, style: mono(Fs.small, color: c.muted)),
              onTap: () => Navigator.of(sheet).pop('copySessionId'),
            ),
            if (resumeCmd != null)
              RowTile(
                chevron: false,
                leading: ReiconView(
                  Reicons.terminal,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(l.historyCopyResumeCommand),
                onTap: () => Navigator.of(sheet).pop('copyResume'),
              ),
            RowTile(
              chevron: false,
              leading: ReiconView(
                Reicons.quote,
                size: Ic.button,
                color: c.accent,
              ),
              title: Text(l.historyCopyHandoff),
              onTap: () => Navigator.of(sheet).pop('copyHandoff'),
            ),
          ],
        ),
      );
    },
  );
  if (action == null || !context.mounted) return;
  switch (action) {
    case 'copySessionId':
      await copySessionText(context, session.id);
    case 'copyResume':
      if (resumeCmd != null) {
        await copySessionText(context, resumeCmd);
      }
    case 'copyHandoff':
      await copySessionText(context, historyHandoffText(session));
  }
}

class _RenameSessionDialog extends StatefulWidget {
  const _RenameSessionDialog({required this.tab});

  final SessionTab tab;

  @override
  State<_RenameSessionDialog> createState() => _RenameSessionDialogState();
}

class _RenameSessionDialogState extends State<_RenameSessionDialog> {
  late final _field = TextEditingController(text: widget.tab.customName ?? '');

  @override
  void dispose() {
    _field.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final l = context.l10n;
    final hint = cleanTitle(widget.tab.title).trim();
    return AlertDialog(
      scrollable: true,
      title: Text(l.sessionRenameTitle),
      content: SizedBox(
        width: double.maxFinite,
        child: TextField(
          controller: _field,
          autofocus: true,
          textInputAction: TextInputAction.done,
          onSubmitted: (v) => Navigator.pop(context, v),
          decoration: InputDecoration(
            hintText: hint.isEmpty ? l.sessionRenameHint : hint,
            helperText: l.sessionRenameHelper,
            helperMaxLines: 2,
          ),
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.pop(context),
          child: Text(l.commonCancel),
        ),
        FilledButton(
          onPressed: () => Navigator.pop(context, _field.text),
          child: Text(l.commonSave),
        ),
      ],
    );
  }
}
