import 'dart:convert';

import 'package:flutter/material.dart';

import '../chat/composer_attachments.dart';
import '../l10n/l10n.dart';
import '../ui/theme.dart';
import '../voice/voice_bar.dart';
import '../voice/voice_controller.dart';
import '../ui/reicon.dart';

/// 校验并编码终端「仅填入（不回车）」的字节流：
/// - 手机本地的 DECSET 2004（括号粘贴）状态可能落后于远端 PTY，因此「仅填入」只允许安全单行纯文本，
///   拒绝任何换行（`\n` / `\r`）与所有控制字符（含 Tab、ESC、DEL），防误触发命令或补全；多行草稿请使用「发送」。
List<int>? encodeSafeTerminalPaste(String text) {
  if (text.isEmpty) return null;
  for (final code in text.codeUnits) {
    if (code < 0x20 || code == 0x7f) return null;
  }
  return utf8.encode(text);
}

/// 快捷键栏「草稿 / 语音」键这一下该做什么。
enum DraftKeyAction { open, finish, ignore, collapse }

/// 收着时展开草稿栏并聚焦输入框，让人先打字（录音走栏里的麦克风，引擎没配好也不会一点就弹错打断）；
/// 录音中这个键是亮的，点它是停录并转写，不丢录音；停录、转写中不响应（取消用录音行里的叉）；
/// 其余时候收起（启动中还没录到东西，由调用方一并取消）。
DraftKeyAction draftKeyAction({
  required bool draftOpen,
  required VoiceStage stage,
}) {
  if (!draftOpen) return DraftKeyAction.open;
  return switch (stage) {
    VoiceStage.recording => DraftKeyAction.finish,
    VoiceStage.stopping || VoiceStage.transcribing => DraftKeyAction.ignore,
    _ => DraftKeyAction.collapse,
  };
}

/// 快捷键栏「清空」键这一下该清哪里：草稿栏还是远端终端输入框。
enum ClearKeyTarget { draft, terminal }

/// 焦点明确在终端时清终端；否则只要草稿栏可见且有内容就清草稿（录音完不抢焦点也能一键清掉）；
/// 草稿栏为空时仍清终端，常驻模式下连按两次即可先清草稿再清终端。
ClearKeyTarget clearKeyTarget({
  required bool terminalFocused,
  required bool draftVisible,
  required bool draftHasText,
}) {
  if (terminalFocused) return ClearKeyTarget.terminal;
  if (draftVisible && draftHasText) return ClearKeyTarget.draft;
  return ClearKeyTarget.terminal;
}

/// 单行草稿/语音栏的基准高度：外边距 6×2 + 胶囊边框 1×2 + 胶囊内边距 4×2 + 34 按钮行 = 56。
/// 常驻模式下终端可视高度直接扣掉这部分，首帧就刚好停在语音条上方、不遮挡底部会话也不裁切顶部；
/// 多行输入、实时预览或重试条多出的高度仍并入 covered 走 keyboardLift，不触发 PTY resize。
const terminalDraftBarBaseHeight = 56.0;

/// 终端页底部的草稿输入栏（Staged Input）：
/// 浮在 [TerminalKeyBar] 正上方，通过 [onHeightChanged] 把实际高度回报给终端页，
/// 常驻模式下单行基准高度由终端预留，超出部分并入 covered；折叠模式下整段并入 covered，均不触发 PTY resize。
class TerminalDraftBar extends StatefulWidget {
  const TerminalDraftBar({
    super.key,
    required this.controller,
    required this.focusNode,
    required this.voice,
    required this.canSend,
    required this.sending,
    required this.onSend,
    required this.onPasteOnly,
    this.attachments = const [],
    this.onRemoveAttachment,
    this.onTapAttachment,
    this.onCollapse,
    this.onToggleKeyBar,
    this.keyBarOpen = false,
    this.animate = true,
    required this.onHeightChanged,
  });

  final TextEditingController controller;
  final FocusNode focusNode;
  final VoiceController voice;
  final bool canSend;
  final bool sending;
  final VoidCallback onSend;
  final VoidCallback onPasteOnly;
  final List<ComposerAttachment> attachments;
  final ValueChanged<int>? onRemoveAttachment;
  final ValueChanged<int>? onTapAttachment;
  final VoidCallback? onCollapse;
  final VoidCallback? onToggleKeyBar;
  final bool keyBarOpen;
  final bool animate;
  final ValueChanged<double> onHeightChanged;

  @override
  State<TerminalDraftBar> createState() => _TerminalDraftBarState();
}

class _TerminalDraftBarState extends State<TerminalDraftBar> {
  final _boxKey = GlobalKey();
  double _lastHeight = 0;

  void _reportHeight() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      final box = _boxKey.currentContext?.findRenderObject();
      if (box is! RenderBox || !box.hasSize) return;
      final h = box.size.height;
      if ((h - _lastHeight).abs() > 0.5) {
        _lastHeight = h;
        widget.onHeightChanged(h);
      }
    });
  }

  @override
  void dispose() {
    if (_lastHeight > 0) {
      final cb = widget.onHeightChanged;
      WidgetsBinding.instance.addPostFrameCallback((_) => cb(0));
    }
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final content = ListenableBuilder(
      listenable: Listenable.merge([
        widget.controller,
        widget.voice,
        widget.focusNode,
      ]),
      builder: (context, _) {
        _reportHeight();
        return _buildBar(context);
      },
    );
    if (!widget.animate) return content;
    final reduced = reduceMotionOf(context);
    // 折叠模式展开时淡入并上移 8（和弹框一样）；只改变换和透明度，栏高第一帧就定了，终端不跟着逐帧挪。
    return TweenAnimationBuilder<double>(
      tween: Tween(begin: 0, end: 1),
      duration: reduced ? Duration.zero : const Duration(milliseconds: 180),
      curve: Curves.easeOutCubic,
      builder: (context, t, child) => Opacity(
        opacity: t,
        child: Transform.translate(
          offset: Offset(0, 8 * (1 - t)),
          child: child,
        ),
      ),
      child: content,
    );
  }

  Widget _buildBar(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final voice = widget.voice;
    final text = widget.controller.text;
    final hasText = text.trim().isNotEmpty;
    final hasAttachments = widget.attachments.isNotEmpty;
    final hasContent = hasText || hasAttachments;
    final busyVoice = voice.isBusy;
    final canAct = hasContent && widget.canSend && !widget.sending && !busyVoice;
    // 与「仅填入」的拦截用同一个判断：正文为空时只要有附件即可单行填入；有文字（含纯换行）则走安全校验。
    final pasteSafe = text.isEmpty
        ? hasAttachments
        : encodeSafeTerminalPaste(text) != null;
    final focused = widget.focusNode.hasFocus;

    return Container(
      key: _boxKey,
      color: c.band,
      child: SafeArea(
        top: false,
        bottom: false,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(10, 6, 10, 6),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (voice.hasFailedRetry) VoiceRetryStrip(controller: voice),
              Container(
                key: const Key('terminal-draft-bar'),
                decoration: BoxDecoration(
                  color: c.card,
                  borderRadius: BorderRadius.circular(Rd.composer),
                  border: Border.all(
                    color: voiceCapsuleBorderColor(
                      c,
                      voice: voice,
                      focused: focused,
                    ),
                  ),
                ),
                padding: const EdgeInsets.all(4),
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    if (hasAttachments && widget.onRemoveAttachment != null)
                      ComposerAttachmentTray(
                        attachments: widget.attachments,
                        enabled: !widget.sending && !busyVoice,
                        onRemove: widget.onRemoveAttachment!,
                        onTap: widget.onTapAttachment,
                      ),
                    Row(
                      crossAxisAlignment: CrossAxisAlignment.end,
                      children: [
                        if (widget.onCollapse case final onCollapse?)
                          ComposerIconButton(
                            key: const Key('terminal-draft-collapse'),
                            icon: Reicons.chevronDown,
                            tooltip: l.terminalDraftHide,
                            onPressed: busyVoice ? null : onCollapse,
                          )
                        else if (widget.onToggleKeyBar
                            case final onToggleKeyBar?)
                          ComposerIconButton(
                            key: const Key('terminal-toggle-keybar'),
                            icon: Reicons.command,
                            tooltip: l.terminalToggleKeyBar,
                            color: widget.keyBarOpen ? c.accent : null,
                            onPressed: busyVoice ? null : onToggleKeyBar,
                          )
                        else
                          const SizedBox(width: 4),
                        Expanded(
                          child: VoiceInlineField(
                            controller: widget.controller,
                            voice: voice,
                            enabled: !widget.sending,
                            padding: const EdgeInsets.all(6),
                            child: TextField(
                              key: const Key('terminal-draft-field'),
                              controller: widget.controller,
                              focusNode: widget.focusNode,
                              minLines: 1,
                              maxLines: 6,
                              // 多行显示靠 maxLines 控制；keyboardType 用 text 配合 send，避免输入法强行把右下角覆写成换行
                              keyboardType: TextInputType.text,
                              textInputAction: TextInputAction.send,
                              // 不可动态切换 enableInteractiveSelection：Flutter 在 didUpdateWidget 不会同步它到 iOS 原生层，
                              // 空框获焦后锁死为 false 会导致键盘滑动移动光标失效；仅空框禁用放大镜以免干扰按住说话
                              magnifierConfiguration: text.isEmpty
                                  ? TextMagnifierConfiguration.disabled
                                  : null,
                              onEditingComplete: () =>
                                  widget.controller.clearComposing(),
                              onSubmitted: (_) {
                                if (canAct) widget.onSend();
                              },
                              // 草稿是要进终端的命令：iOS 的智能引号、破折号和自动更正会把 " -- 换成排版字符，命令直接坏掉
                              autocorrect: false,
                              smartQuotesType: SmartQuotesType.disabled,
                              smartDashesType: SmartDashesType.disabled,
                              style: TextStyle(
                                fontSize: Fs.body,
                                color: c.text,
                                height: Lh.body,
                              ),
                              decoration: InputDecoration(
                                isDense: true,
                                filled: false,
                                border: InputBorder.none,
                                enabledBorder: InputBorder.none,
                                focusedBorder: InputBorder.none,
                                // 单行 21 + 6 + 6，不超过 34 的按钮：和内联语音态同高
                                contentPadding: const EdgeInsets.all(6),
                                hintText: l.terminalDraftHint,
                                hintStyle: TextStyle(
                                  fontSize: Fs.body,
                                  color: c.faint,
                                ),
                              ),
                            ),
                          ),
                        ),
                        if (busyVoice) VoiceInlineTrailing(controller: voice),
                        if (!busyVoice)
                          // 填入离发送隔一个麦克风：误触的后果是开始录音，不是执行命令
                          ComposerIconButton(
                            key: const Key('terminal-draft-paste'),
                            icon: Reicons.input,
                            tooltip: pasteSafe || !hasContent
                                ? l.terminalDraftPaste
                                : l.terminalDraftPasteUnsafe,
                            onPressed: canAct ? widget.onPasteOnly : null,
                            color: canAct && pasteSafe ? c.muted : c.faint,
                          ),
                        if (!busyVoice || voice.isHolding)
                          VoiceMicButton(
                            controller: voice,
                            onPressed: widget.sending ? null : voice.start,
                          ),
                        if (!busyVoice) ...[
                          const SizedBox(width: 4),
                          ComposerSendButton(
                            key: const Key('terminal-draft-send'),
                            ready: canAct,
                            busy: widget.sending,
                            tooltip: l.terminalDraftSend,
                            onPressed: widget.onSend,
                            onLongPress: () => insertComposerNewline(
                              widget.controller,
                              focusNode: widget.focusNode,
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
      ),
    );
  }
}
