import 'package:flutter/material.dart';

import '../l10n/l10n.dart';
import 'dock_widgets.dart';
import 'prompt.dart';
import '../ui/theme.dart';
import 'chat_style.dart';

class ApprovalCard extends StatelessWidget {
  const ApprovalCard({
    super.key,
    required this.approval,
    required this.busy,
    required this.onDecision,
    this.permId = 'active',
    this.fullCommand = '',
    this.workspace = '',
    this.blockedSegments = const [],
    this.ruleLabel = '',
    this.allowRoundEligible = false,
    this.onPeekTerminal,
  });

  final Approval approval;
  final bool busy;
  final void Function(String key) onDecision;
  final String permId;
  final String fullCommand;
  final String workspace;
  final List<String> blockedSegments;
  final String ruleLabel;
  final bool allowRoundEligible;
  final VoidCallback? onPeekTerminal;

  @override
  Widget build(BuildContext context) {
    return ChatPermissionDock(
      canWrite: true,
      onPeekTerminal: onPeekTerminal == null ? null : (_) => onPeekTerminal!(),
      onDecide: (_, behavior) {
        final key = switch (behavior) {
          'allow' => allowKey,
          'deny' => denyKey,
          _ => behavior,
        };
        onDecision(key);
      },
      items: [
        ChatPermissionItem(
          id: permId,
          tool: approval.tool,
          summary: approval.summary,
          fullCommand: fullCommand,
          workspace: workspace,
          blockedSegments: blockedSegments,
          ruleLabel: ruleLabel,
          allowRoundEligible: allowRoundEligible,
          busy: busy,
        ),
      ],
    );
  }
}

class QuestionCard extends StatefulWidget {
  const QuestionCard({
    super.key,
    required this.questions,
    required this.onSubmit,
  });

  final List<AskQuestion> questions;
  final void Function(List<String> lines) onSubmit;

  @override
  State<QuestionCard> createState() => _QuestionCardState();
}

class _QuestionCardState extends State<QuestionCard> {
  final _selected = <int, Set<String>>{};
  final _other = <int, TextEditingController>{};

  @override
  void dispose() {
    for (final controller in _other.values) {
      controller.dispose();
    }
    super.dispose();
  }

  TextEditingController _otherOf(int index) =>
      _other.putIfAbsent(index, TextEditingController.new);

  bool get _ready {
    for (var i = 0; i < widget.questions.length; i++) {
      final other = _other[i]?.text.trim() ?? '';
      if ((_selected[i]?.isNotEmpty ?? false) || other.isNotEmpty) continue;
      return false;
    }
    return widget.questions.isNotEmpty;
  }

  void _submit() {
    final lines = <String>[];
    for (var i = 0; i < widget.questions.length; i++) {
      final other = _other[i]?.text.trim() ?? '';
      if (other.isNotEmpty) {
        lines.add(other);
        continue;
      }
      lines.add(formatAnswer(widget.questions[i], [...?_selected[i]]));
    }
    widget.onSubmit(lines);
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final questions = widget.questions;
    return Container(
      margin: const EdgeInsets.fromLTRB(12, 0, 12, 8),
      padding: const EdgeInsets.fromLTRB(14, 12, 14, 12),
      constraints: BoxConstraints(
        maxHeight: MediaQuery.sizeOf(context).height * 0.5,
      ),
      decoration: askCard(c),
      // 题目多时只滚题目，提交按钮一直在卡片底部
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Flexible(
            child: SingleChildScrollView(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  for (var i = 0; i < questions.length; i++) ...[
                    if (questions[i].header != null)
                      Padding(
                        padding: const EdgeInsets.only(bottom: 2),
                        child: Text(
                          questions[i].header!,
                          style: TextStyle(color: c.accent, fontSize: Fs.small),
                        ),
                      ),
                    Text(
                      questions[i].question,
                      style: TextStyle(
                        fontSize: Fs.body,
                        fontWeight: Fw.bold,
                        color: c.text,
                      ),
                    ),
                    const SizedBox(height: 8),
                    Wrap(
                      spacing: 6,
                      runSpacing: 6,
                      children: [
                        for (final option in questions[i].options)
                          FilterChip(
                            label: Text(option.label),
                            showCheckmark: false,
                            side: BorderSide.none,
                            backgroundColor: c.fill,
                            selectedColor: c.tint,
                            labelStyle: TextStyle(
                              color:
                                  (_selected[i]?.contains(option.label) ??
                                      false)
                                  ? c.accent
                                  : c.text,
                            ),
                            shape: RoundedRectangleBorder(
                              borderRadius: BorderRadius.circular(Rd.button),
                            ),
                            selected:
                                _selected[i]?.contains(option.label) ?? false,
                            onSelected: (selected) => setState(() {
                              final set = _selected.putIfAbsent(i, () => {});
                              if (questions[i].multiSelect) {
                                selected
                                    ? set.add(option.label)
                                    : set.remove(option.label);
                              } else {
                                set
                                  ..clear()
                                  ..add(option.label);
                                _otherOf(i).clear();
                              }
                            }),
                          ),
                      ],
                    ),
                    const SizedBox(height: 8),
                    TextField(
                      controller: _otherOf(i),
                      decoration: InputDecoration(
                        hintText: context.l10n.chatOtherAnswer,
                        isDense: true,
                      ),
                      onChanged: (_) => setState(() {}),
                    ),
                    const SizedBox(height: 12),
                  ],
                ],
              ),
            ),
          ),
          Align(
            alignment: Alignment.centerRight,
            child: FilledButton(
              onPressed: _ready ? _submit : null,
              child: Text(context.l10n.chatSubmitAnswer),
            ),
          ),
        ],
      ),
    );
  }
}
