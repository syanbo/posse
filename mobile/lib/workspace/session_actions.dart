import 'package:flutter/material.dart';

import '../app_state.dart';
import '../chat/transcript.dart' show chatWho;
import '../l10n/l10n.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'models.dart';
import '../ui/reicon.dart';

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
  final rpc = model.rpc;
  if (rpc == null) return false;
  try {
    await rpc.call('terminal.pin', {
      'terminal': tab.terminalId,
      'pinned': pinned,
      if (ifNotParked) 'ifNotParked': true,
    });
  } catch (error) {
    if (context.mounted) {
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(friendlyError(error, l))));
    }
    return false;
  }
  await model.refreshWorktrees();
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
  final rpc = model.rpc;
  if (rpc == null) return false;
  try {
    await rpc.call(
      pinBeforeClose ? 'terminal.park' : 'terminal.close',
      {'terminal': tab.terminalId},
    );
  } catch (error) {
    if (context.mounted) {
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(friendlyError(error, l))));
    }
    return false;
  }
  await model.refreshWorktrees();
  return true;
}

/// 首页工作区列表里长按 Agent 会话行的操作面板：固定/取消固定、打开休眠会话或关闭。
Future<String?> showSessionRowActions(
  BuildContext context,
  SessionTab tab, {
  bool supportsPin = true,
}) {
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
      return SingleChildScrollView(
        padding: EdgeInsets.only(bottom: bottom),
        child: Section(
          inset: 48,
          children: [
            if (tab.parked) ...[
              if (supportsPin) ...[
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
              ],
            ] else ...[
              if (supportsPin || tab.pinned)
                RowTile(
                  chevron: false,
                  leading: ReiconView(
                    Reicons.pin,
                    size: Ic.button,
                    color: c.accent,
                  ),
                  title: Text(tab.pinned ? l.sessionUnpin : l.sessionPin),
                  onTap: () => Navigator.of(sheet).pop(tab.pinned ? 'unpin' : 'pin'),
                ),
              RowTile(
                chevron: false,
                leading: ReiconView(
                  Reicons.close,
                  size: Ic.button,
                  color: c.danger,
                ),
                title: Text(
                  l.sessionCloseSession,
                  style: TextStyle(color: c.danger),
                ),
                onTap: () => Navigator.of(sheet).pop('close'),
              ),
            ],
          ],
        ),
      );
    },
  );
}

/// 会话页、终端页右上角的"更多"：从底部滑上来的面板，和电脑列表的操作面板一样。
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
      return SingleChildScrollView(
        padding: EdgeInsets.only(bottom: bottom),
        child: Section(
            inset: 48,
            children: [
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
                  subtitle: Text(l.sessionMediaNote),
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
                  subtitle: Text(l.sessionToolsNote),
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
              if (tab.agent != null && !tab.parked && (supportsPin || tab.pinned))
                RowTile(
                  chevron: false,
                  leading: ReiconView(
                    Reicons.pin,
                    size: Ic.button,
                    color: c.accent,
                  ),
                  title: Text(tab.pinned ? l.sessionUnpin : l.sessionPin),
                  onTap: () => Navigator.of(sheet).pop(tab.pinned ? 'unpin' : 'pin'),
                ),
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
          ),
      );
    },
  );
}
