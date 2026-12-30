import 'dart:async';
import 'dart:math';

import 'package:flutter/material.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../usage/usage.dart' show agentTitle;
import '../workspace/agent_models.dart';
import '../workspace/models.dart';
import '../workspace/workspace.dart';
import 'api.dart';
import 'forms.dart';
import 'models.dart';

/// 成员页上点了的操作：保存成功，或编辑时下面的打开终端、继续、重启（交回讨论页去做）。
enum MemberOutcome { saved, open, resume, restart }

/// 编辑自己的 Agent：整页表单。
Future<MemberOutcome?> openMemberPage(
  BuildContext context, {
  required DiscussionApi api,
  required String discussion,
  required DiscJson member,
  required String workspace,
  String? project,
  List<DiscJson> members = const [],
  bool live = false,
  bool resumable = false,
}) => Navigator.push<MemberOutcome>(
  context,
  MaterialPageRoute(
    builder: (_) => MemberPage(
      api: api,
      discussion: discussion,
      member: member,
      workspace: workspace,
      project: project,
      members: members,
      live: live,
      resumable: resumable,
    ),
  ),
);

class MemberPage extends StatefulWidget {
  const MemberPage({
    super.key,
    required this.api,
    required this.discussion,
    required this.member,
    required this.workspace,
    this.project,
    this.members = const [],
    this.live = false,
    this.resumable = false,
  });
  final DiscussionApi api;
  final String discussion, workspace;
  final DiscJson member;
  final String? project;
  final List<DiscJson> members;
  final bool live, resumable;
  @override
  State<MemberPage> createState() => _MemberPageState();
}

class _MemberPageState extends State<MemberPage> {
  DiscJson get m => widget.member;
  late final name = TextEditingController(text: discText(m, 'name'));
  late final model = TextEditingController(text: discText(m, 'model'));
  late final effort = TextEditingController(text: discText(m, 'effort'));
  final worktree = TextEditingController(text: _worktreeName());
  final base = TextEditingController();
  late String workspace = widget.workspace;
  late String agent = discText(m, 'agent');

  /// 0 用已有工作区，1 新建 worktree。
  int mode = 0;
  bool applyNow = false;
  bool busy = false;

  /// 发出去还没有确定结果的请求：结果未知时原样重发，不换请求 ID。
  DiscJson? request;
  Object? error;
  DiscJson errorData = {};
  bool uncertain = false;

  List<WorktreeRow> get rows => widget.api.model.worktrees
      .where(
        (row) =>
            widget.project == null || row.id.startsWith('${widget.project}::'),
      )
      .toList();

  List<String> get agents {
    final supported = widget.api.model.agents.where(isSupportedAgent).toList();
    return [
      ...supported,
      if (agent.isNotEmpty && !supported.contains(agent)) agent,
    ];
  }

  /// 只有 git 项目能新建 worktree：看选中的（或第一个）工作区有没有分支。
  bool get git {
    final row = rows.where((r) => r.id == workspace).firstOrNull;
    return row != null && (row.branch.isNotEmpty || row.isWorktree);
  }

  static String _worktreeName() {
    final r = Random.secure();
    const abc = 'abcdefghijklmnopqrstuvwxyz0123456789';
    return 'discuss-${List.generate(4, (_) => abc[r.nextInt(abc.length)]).join()}';
  }

  void _onModelChanged() {
    if (!mounted) return;
    setState(() {});
  }

  @override
  void initState() {
    super.initState();
    widget.api.model.addListener(_onModelChanged);
    unawaited(widget.api.model.refreshAgents());
    // 编辑时手机上的工作区列表可能还没刷新到成员的那个：不能悄悄换成第一个，只在空的时候补
    if (workspace.isEmpty && rows.isNotEmpty) workspace = rows.first.id;
    if (agent.isEmpty && agents.isNotEmpty) agent = agents.first;
  }

  @override
  void dispose() {
    widget.api.model.removeListener(_onModelChanged);
    for (final c in [name, model, effort, worktree, base]) {
      c.dispose();
    }
    super.dispose();
  }

  bool get ready =>
      !busy &&
      agent.isNotEmpty &&
      name.text.trim().isNotEmpty &&
      (mode == 0 || !git || worktree.text.trim().isNotEmpty);

  Future<void> save() async {
    if (!ready) return;
    setState(() {
      busy = true;
      error = null;
    });
    final newTree = mode == 1 && git;
    request ??= {
      'discussion': widget.discussion,
      'member': m['id'],
      'name': name.text.trim(),
      'agent': agent,
      'model': model.text.trim(),
      'effort': effort.text.trim(),
      'workspace': workspace,
      if (newTree) 'worktree': worktree.text.trim(),
      if (newTree) 'base': base.text.trim(),
      'applyNow': applyNow,
      'clientId': discRequestId(),
    };
    try {
      await widget.api.call('member.update', request!);
      if (mounted) Navigator.pop(context, MemberOutcome.saved);
    } catch (e) {
      final data = e is RpcException ? discMap(e.data) : <String, Object?>{};
      final unknown =
          e is! RpcException ||
          ['closed', 'timeout', 'internal_error'].contains(e.code) ||
          data['unknown'] == true ||
          discText(data, 'worktree').isNotEmpty;
      if (mounted) {
        setState(() {
          error = e;
          busy = false;
          uncertain = unknown;
          errorData = data;
          if (!unknown) request = null;
        });
      }
    }
  }

  Future<void> startOver() async {
    final l = context.l10n;
    if (!await showPosseConfirm(
      context,
      title: l.discNewRequest,
      body: l.discNewRequestWarning,
      confirm: l.discNewRequest,
      tone: ConfirmTone.warning,
    )) {
      return;
    }
    if (!mounted) return;
    setState(() {
      request = null;
      uncertain = false;
      error = null;
      errorData = {};
      worktree.text = _worktreeName();
    });
  }

  Widget field(TextEditingController c, {String? hint, int lines = 1}) =>
      TextField(
        controller: c,
        enabled: request == null && !busy,
        minLines: 1,
        maxLines: lines,
        onChanged: (_) => setState(() {}),
        decoration: InputDecoration(hintText: hint),
      );

  Widget workspacePicker(bool locked) => DropdownButtonFormField<String>(
    key: ValueKey('ws/$workspace'),
    initialValue: rows.any((r) => r.id == workspace) ? workspace : null,
    isExpanded: true,
    items: [
      for (final row in rows)
        DropdownMenuItem(
          value: row.id,
          child: Text(worktreeLabel(row), overflow: TextOverflow.ellipsis),
        ),
    ],
    onChanged: locked ? null : (v) => setState(() => workspace = v ?? ''),
  );

  @override
  Widget build(BuildContext context) {
    final l = context.l10n;
    final c = PosseColors.of(context);
    final locked = request != null || busy;
    final list = agents;
    final hasWorker = discText(m, 'taskId').isNotEmpty;
    final ops = <Widget>[
      if (widget.live)
        RowTile(
          title: Text(l.discOpenWorker),
          onTap: busy ? null : () => Navigator.pop(context, MemberOutcome.open),
        ),
      if (widget.resumable)
        RowTile(
          title: Text(l.discResume),
          chevron: false,
          onTap: busy
              ? null
              : () => Navigator.pop(context, MemberOutcome.resume),
        ),
      RowTile(
        title: Text(l.discRestart),
        chevron: false,
        onTap: busy
            ? null
            : () => Navigator.pop(context, MemberOutcome.restart),
      ),
    ];
    return PopScope(
      canPop: !busy,
      child: Scaffold(
        appBar: AppBar(
          title: Text(l.discEditMember),
          actions: [
            if (busy)
              const Padding(
                padding: EdgeInsets.symmetric(horizontal: 20),
                child: HexSpinner(size: Ic.medium),
              )
            else
              Padding(
                padding: const EdgeInsets.only(right: 8),
                child: TextButton(
                  // 顶栏里的文字按钮不要底色，和返回、图标按钮一样平
                  style: TextButton.styleFrom(
                    backgroundColor: Colors.transparent,
                    foregroundColor: PosseColors.of(context).accent,
                  ),
                  onPressed: ready ? save : null,
                  child: Text(error != null ? l.discRetry : l.discSave),
                ),
              ),
          ],
        ),
        body: SideSafe(
          child: ListView(
            padding: const EdgeInsets.only(top: 8, bottom: 32),
            children: [
              if (error != null)
                NoticeBar(
                  [
                    friendlyError(error!, l),
                    if (uncertain) l.discUnknown,
                    if (discText(errorData, 'worktree').isNotEmpty)
                      discText(errorData, 'worktree'),
                  ].join('\n'),
                )
              else if (uncertain)
                NoticeBar(l.discUnknown),
              if (uncertain)
                Padding(
                  padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
                  child: Align(
                    alignment: Alignment.centerLeft,
                    child: TextButton(
                      onPressed: busy ? null : startOver,
                      child: Text(l.discNewRequest),
                    ),
                  ),
                ),
              FormBlock(
                label: l.discAgent,
                child: list.isEmpty
                    ? Text(
                        l.discNoAgents,
                        style: TextStyle(fontSize: Fs.body, color: c.muted),
                      )
                    : list.length <= 4
                    ? IgnorePointer(
                        ignoring: locked,
                        child: Segmented(
                          labels: [for (final a in list) agentTitle(a)],
                          leading: [
                            for (final a in list)
                              AgentTile(agent: a, size: Ic.small),
                          ],
                          selected: max(0, list.indexOf(agent)),
                          onChanged: (i) => setState(() {
                            agent = list[i];
                          }),
                        ),
                      )
                    : DropdownButtonFormField<String>(
                        key: ValueKey('agent/$agent'),
                        initialValue: agent,
                        items: [
                          for (final a in list)
                            DropdownMenuItem(
                              value: a,
                              child: Row(
                                mainAxisSize: MainAxisSize.min,
                                children: [
                                  AgentTile(agent: a, size: Ic.small),
                                  const SizedBox(width: 8),
                                  Text(agentTitle(a)),
                                ],
                              ),
                            ),
                        ],
                        onChanged: locked
                            ? null
                            : (v) => setState(() {
                                agent = v ?? agent;
                              }),
                      ),
              ),
              FormBlock(label: l.discName, child: field(name)),
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: 16),
                child: Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Expanded(
                      child: FormBlock(
                        label: l.discModelLabel,
                        padding: EdgeInsets.zero,
                        child: field(model, hint: l.discDefault),
                      ),
                    ),
                    const SizedBox(width: 12),
                    Expanded(
                      child: FormBlock(
                        label: l.discEffortLabel,
                        padding: EdgeInsets.zero,
                        child: field(effort, hint: l.discDefault),
                      ),
                    ),
                  ],
                ),
              ),
              const SizedBox(height: 16),
              FormBlock(
                label: l.discWorkDir,
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    if (git) ...[
                      IgnorePointer(
                        ignoring: locked,
                        child: Segmented(
                          labels: [
                            l.discExistingWorkspace,
                            l.discNewWorktreeMode,
                          ],
                          selected: mode,
                          onChanged: (i) => setState(() => mode = i),
                        ),
                      ),
                      const SizedBox(height: 8),
                    ],
                    if (mode == 0 || !git) workspacePicker(locked),
                    if (mode == 1 && git) ...[
                      FormBlock(
                        label: l.discWorktreeName,
                        padding: const EdgeInsets.only(top: 4),
                        child: field(worktree),
                      ),
                      FormBlock(
                        label: l.discBase,
                        padding: const EdgeInsets.only(top: 12),
                        child: field(base, hint: l.discDefault),
                      ),
                    ],
                  ],
                ),
              ),
              if (hasWorker)
                Section(
                  margin: const EdgeInsets.fromLTRB(16, 4, 16, 20),
                  children: [
                    RowTile(
                      title: Text(l.discApplyNow),
                      chevron: false,
                      trailing: PosseSwitch(
                        value: applyNow,
                        onChanged: (v) {
                          if (!locked) setState(() => applyNow = v);
                        },
                      ),
                    ),
                  ],
                ),
              const SizedBox(height: 12),
              Section(children: ops),
            ],
          ),
        ),
      ),
    );
  }
}
