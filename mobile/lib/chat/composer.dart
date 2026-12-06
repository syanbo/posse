import 'dart:typed_data';

import 'package:flutter/material.dart';

import '../l10n/l10n.dart';
import '../ui/theme.dart';
import '../voice/voice_bar.dart';
import '../voice/voice_controller.dart';
import '../ui/reicon.dart';

/// 对话页底部的输入区：待发的图片、选图按钮、输入框和发送按钮。状态都在对话页里，这里只画。
class ChatComposer extends StatelessWidget {
  const ChatComposer({
    super.key,
    required this.controller,
    required this.images,
    required this.sending,
    required this.connected,
    required this.ended,
    required this.hint,
    required this.onChanged,
    required this.onSubmit,
    required this.onPickImage,
    required this.onRemoveImage,
    required this.onPaste,
    required this.onContentInserted,
    this.voice,
  });

  final TextEditingController controller;
  final List<Uint8List> images;
  final bool sending;
  final bool connected;

  /// 会话已经结束：不能再输入，换成一行说明。
  final bool ended;
  final String hint;
  final ValueChanged<String> onChanged;
  final VoidCallback onSubmit;
  final VoidCallback onPickImage;
  final ValueChanged<int> onRemoveImage;

  /// 菜单里的粘贴：只认文字和图片，由对话页读剪贴板。
  final VoidCallback onPaste;
  final ValueChanged<KeyboardInsertedContent> onContentInserted;
  final VoiceController? voice;

  void _pasteFromMenu(EditableTextState state) {
    state.hideToolbar();
    onPaste();
  }

  /// 系统菜单和 Flutter 菜单的粘贴都走同一条：只认文字和图片。
  Widget _composerMenu(BuildContext context, EditableTextState state) {
    if (SystemContextMenu.isSupported(context)) {
      final label = WidgetsLocalizations.of(context).pasteButtonLabel;
      final items = <IOSSystemContextMenuItem>[];
      var sawPaste = false;
      for (final item in SystemContextMenu.getDefaultItems(state)) {
        if (item is IOSSystemContextMenuItemPaste) {
          sawPaste = true;
          items.add(
            IOSSystemContextMenuItemCustom(
              title: label,
              onPressed: () => _pasteFromMenu(state),
            ),
          );
        } else {
          items.add(item);
        }
      }
      if (!sawPaste) {
        items.add(
          IOSSystemContextMenuItemCustom(
            title: label,
            onPressed: () => _pasteFromMenu(state),
          ),
        );
      }
      return SystemContextMenu.editableText(
        editableTextState: state,
        items: items,
      );
    }
    final items = state.contextMenuButtonItems.map((item) {
      if (item.type != ContextMenuButtonType.paste) return item;
      return item.copyWith(onPressed: () => _pasteFromMenu(state));
    }).toList();
    if (!items.any((item) => item.type == ContextMenuButtonType.paste)) {
      items.add(
        ContextMenuButtonItem(
          type: ContextMenuButtonType.paste,
          onPressed: () => _pasteFromMenu(state),
        ),
      );
    }
    return AdaptiveTextSelectionToolbar.buttonItems(
      anchors: state.contextMenuAnchors,
      buttonItems: items,
    );
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    if (ended) {
      return SafeArea(
        top: false,
        child: Container(
          width: double.infinity,
          margin: const EdgeInsets.fromLTRB(12, 4, 12, 8),
          padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 14),
          decoration: BoxDecoration(
            color: c.fill,
            borderRadius: BorderRadius.circular(Rd.composer),
          ),
          child: Text(
            context.l10n.chatEndedNote,
            style: TextStyle(
              fontSize: Fs.small,
              height: Lh.body,
              color: c.muted,
            ),
          ),
        ),
      );
    }
    final voiceCtrl = voice;
    if (voiceCtrl != null) {
      return ListenableBuilder(
        listenable: Listenable.merge([voiceCtrl, controller]),
        builder: (context, _) => _buildComposer(context, c, voiceCtrl),
      );
    }
    return _buildComposer(context, c, null);
  }

  Widget _buildComposer(
    BuildContext context,
    PosseColors c,
    VoiceController? voiceCtrl,
  ) {
    final busyVoice = voiceCtrl != null && voiceCtrl.isBusy;
    final ready =
        !sending &&
        !busyVoice &&
        connected &&
        (images.isNotEmpty || controller.text.trim().isNotEmpty);
    return SafeArea(
      top: false,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(10, 2, 10, 6),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            if (voiceCtrl != null && voiceCtrl.hasFailedRetry)
              VoiceRetryStrip(controller: voiceCtrl),
            Container(
              decoration: BoxDecoration(
                color: c.card,
                borderRadius: BorderRadius.circular(Rd.composer),
                border: Border.all(
                  color: voiceCapsuleBorderColor(c, voice: voiceCtrl),
                ),
              ),
              // 四边一样宽：单行时按钮正好在框的正中，多行时停在底部
              padding: const EdgeInsets.all(4),
              child: Column(
                mainAxisSize: MainAxisSize.min,
                children: [
                  if (images.isNotEmpty)
                    SizedBox(
                      height: 56,
                      child: ListView.separated(
                        scrollDirection: Axis.horizontal,
                        padding: const EdgeInsets.fromLTRB(6, 4, 6, 4),
                        itemCount: images.length,
                        separatorBuilder: (_, _) => const SizedBox(width: 8),
                        itemBuilder: (context, index) {
                          return SizedBox(
                            width: 48,
                            height: 48,
                            child: Stack(
                              children: [
                                ClipRRect(
                                  borderRadius: BorderRadius.circular(
                                    Rd.button,
                                  ),
                                  child: Image.memory(
                                    images[index],
                                    width: 48,
                                    height: 48,
                                    fit: BoxFit.cover,
                                  ),
                                ),
                                Positioned(
                                  top: 0,
                                  right: 0,
                                  child: Tooltip(
                                    message: context.l10n.chatRemoveImage,
                                    child: GestureDetector(
                                      onTap: sending
                                          ? null
                                          : () => onRemoveImage(index),
                                      child: const DecoratedBox(
                                        decoration: BoxDecoration(
                                          color: PosseColors.scrimHeavy,
                                          borderRadius: BorderRadius.only(
                                            topRight: Radius.circular(
                                              Rd.button,
                                            ),
                                            bottomLeft: Radius.circular(
                                              Rd.button,
                                            ),
                                          ),
                                        ),
                                        child: SizedBox(
                                          width: 18,
                                          height: 18,
                                          child: ReiconView(
                                            Reicons.close,
                                            size: Ic.inline,
                                            color: Colors.white,
                                          ),
                                        ),
                                      ),
                                    ),
                                  ),
                                ),
                              ],
                            ),
                          );
                        },
                      ),
                    ),
                  Row(
                    // 单行时输入框和 34 的按钮同高；多行时按钮停在底部，不悬在框中间
                    crossAxisAlignment: CrossAxisAlignment.end,
                    children: [
                      ComposerIconButton(
                        icon: Reicons.image,
                        iconSize: Ic.button,
                        tooltip: context.l10n.chatSendImage,
                        onPressed: sending || !connected || busyVoice
                            ? null
                            : onPickImage,
                        color: images.isEmpty ? c.muted : c.accent,
                      ),
                      Expanded(
                        child: VoiceInlineField(
                          controller: controller,
                          voice: voiceCtrl,
                          enabled: !sending,
                          padding: const EdgeInsets.fromLTRB(6, 6, 4, 6),
                          child: TextField(
                            controller: controller,
                            minLines: 1,
                            maxLines: 6,
                            keyboardType: TextInputType.text,
                            textInputAction: TextInputAction.send,
                            // 保持 enableInteractiveSelection 恒定，防止空框获焦后 iOS 键盘滑移光标失效
                            magnifierConfiguration:
                                voiceCtrl != null && controller.text.isEmpty
                                ? TextMagnifierConfiguration.disabled
                                : null,
                            onEditingComplete: () =>
                                controller.clearComposing(),
                            onSubmitted: (_) {
                              if (ready) onSubmit();
                            },
                            onChanged: onChanged,
                            contentInsertionConfiguration:
                                ContentInsertionConfiguration(
                                  onContentInserted: onContentInserted,
                                ),
                            contextMenuBuilder: _composerMenu,
                            style: TextStyle(fontSize: Fs.body, color: c.text),
                            decoration: InputDecoration(
                              hintText: hint,
                              filled: false,
                              border: InputBorder.none,
                              enabledBorder: InputBorder.none,
                              focusedBorder: InputBorder.none,
                              isDense: true,
                              // 单行时和 34 高的发送按钮一样高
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
                      if (busyVoice) VoiceInlineTrailing(controller: voiceCtrl),
                      if (voiceCtrl != null &&
                          (!busyVoice || voiceCtrl.isHolding))
                        VoiceMicButton(
                          controller: voiceCtrl,
                          onPressed: sending ? null : voiceCtrl.start,
                        ),
                      if (!busyVoice) ...[
                        const SizedBox(width: 4),
                        ComposerSendButton(
                          ready: ready,
                          busy: sending,
                          tooltip: context.l10n.chatSend,
                          onPressed: onSubmit,
                          onLongPress: () => insertComposerNewline(
                            controller,
                            onChanged: onChanged,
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
    );
  }
}
