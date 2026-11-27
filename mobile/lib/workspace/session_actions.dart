import 'package:flutter/material.dart';

import '../app_state.dart';
import '../chat/transcript.dart' show chatWho;
import '../l10n/l10n.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'models.dart';
import '../ui/reicon.dart';

/// 确认后关闭一个会话或终端，返回是否关掉了。对话记录还在电脑的会话历史里，关掉的只是终端和里面的程序。
Future<bool> closeSession(
  BuildContext context,
  PosseAppModel model,
  SessionTab tab,
) async {
  final l = context.l10n;
  final who = tab.agent == null ? null : chatWho(l, 'assistant', tab.agent);
  final ok = await showPosseConfirm(
    context,
    title: who == null
        ? l.sessionCloseTerminalConfirm
        : l.sessionCloseSessionConfirm,
    body: who == null
        ? l.sessionCloseTerminalBody(cleanTitle(tab.title))
        : l.sessionCloseSessionBody(who),
    confirm: l.commonClose,
    tone: ConfirmTone.danger,
  );
  if (!ok) return false;
  final rpc = model.rpc;
  if (rpc == null) return false;
  try {
    await rpc.call('terminal.close', {'terminal': tab.terminalId});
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
  bool antigravityCommands = false,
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
              if (antigravityCommands) ...[
                RowTile(
                  chevron: false,
                  leading: ReiconView(
                    Reicons.copy,
                    size: Ic.button,
                    color: c.accent,
                  ),
                  title: Text(l.sessionAntigravityCopySkills),
                  onTap: () => Navigator.of(sheet).pop('/skills'),
                ),
                RowTile(
                  chevron: false,
                  leading: ReiconView(
                    Reicons.copy,
                    size: Ic.button,
                    color: c.accent,
                  ),
                  title: Text(l.sessionAntigravityCopyMcp),
                  subtitle: Text(l.sessionAntigravityMcpNote),
                  onTap: () => Navigator.of(sheet).pop('/mcp'),
                ),
              ],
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
