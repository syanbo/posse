import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../snippets/snippets_model.dart';
import '../snippets/snippets_sheet.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';

/// `/` 快捷面板选中的结果：命令与技能恒为填入草稿栏（`send == false`）；片段支持填入或直接发送。
class QuickPanelResult {
  const QuickPanelResult({
    required this.text,
    this.send = false,
    this.isSnippet = false,
  });

  final String text;
  final bool send;
  final bool isSnippet;
}

/// 快捷命令面板里的单条命令或技能。
class QuickCommandItem {
  const QuickCommandItem({
    required this.name,
    required this.insert,
    this.args = '',
    this.desc = '',
    this.warn = false,
    this.builtin = false,
  });

  final String name;
  final String args;
  final String desc;

  /// 点选后填入草稿栏光标处的文字（带参数提示的命令与技能末尾带空格，无参命令原样）。
  final String insert;
  final bool warn;
  final bool builtin;

  static QuickCommandItem? fromJson(Object? raw) {
    if (raw is! Map) return null;
    final name = raw['name'];
    if (name is! String || name.isEmpty) return null;
    final args = raw['args'] as String? ?? '';
    final insert = raw['insert'] as String?;
    return QuickCommandItem(
      name: name,
      args: args,
      desc: raw['desc'] as String? ?? '',
      insert: (insert != null && insert.isNotEmpty)
          ? insert
          : (args.isNotEmpty ? '$name ' : name),
      warn: raw['warn'] == true,
      builtin: raw['builtin'] == true,
    );
  }
}

/// 单个 agent 的平铺命令与技能列表。
class QuickCommandsData {
  const QuickCommandsData({
    required this.agent,
    this.commands = const [],
    this.skills = const [],
  });

  final String agent;
  final List<QuickCommandItem> commands;
  final List<QuickCommandItem> skills;

  static QuickCommandsData? fromJson(Object? raw, {required String agent}) {
    if (raw is! Map) return null;
    List<QuickCommandItem> parseList(Object? value) {
      final seen = <String>{};
      return [
        if (value is List)
          for (final entry in value)
            if (QuickCommandItem.fromJson(entry) case final item?)
              if (seen.add(item.name)) item,
      ];
    }

    return QuickCommandsData(
      agent: raw['agent'] as String? ?? agent,
      commands: parseList(raw['commands']),
      skills: parseList(raw['skills']),
    );
  }
}

/// 各家 agent 命令默认置顶顺序，高频命令排在最前，其余保持服务端顺序。
const defaultQuickCommandPriority = <String, List<String>>{
  'claude': [
    '/exit',
    '/compact',
    '/clear',
    '/model',
    '/effort',
    '/plan',
    '/resume',
    '/diff',
  ],
  'codex': [
    '/quit',
    '/compact',
    '/new',
    '/model',
    '/plan',
    '/resume',
    '/diff',
    '/review',
  ],
  'grok': [
    '/quit',
    '/compact',
    '/new',
    '/model',
    '/effort',
    '/plan',
    '/resume',
    '/tasks',
  ],
  'antigravity': [
    '/exit',
    '/clear',
    '/model',
    '/effort',
    '/resume',
    '/context',
    '/usage',
    '/skills',
  ],
  'opencode': [
    '/exit',
    '/compact',
    '/new',
    '/models',
    '/sessions',
    '/undo',
    '/redo',
    '/init',
  ],
};

String quickCommandOrderKey(String agent, {required bool skills}) =>
    '$agent:${skills ? 'skill' : 'command'}';

/// 按默认高频置顶和用户自定义排序重排列表：自定义顺序里已经不存在的条目跳过，新增条目接在末尾。
List<QuickCommandItem> orderQuickCommands(
  List<QuickCommandItem> items, {
  required String agent,
  required bool skills,
  List<String>? savedOrder,
}) {
  if (items.isEmpty) return const [];
  var ordered = List<QuickCommandItem>.of(items);
  if (!skills) {
    final prio = defaultQuickCommandPriority[agent];
    if (prio != null && prio.isNotEmpty) {
      final rank = <String, int>{
        for (var i = 0; i < prio.length; i++) prio[i]: i,
      };
      ordered = [
        for (final name in prio)
          for (final it in items)
            if (it.name == name) it,
        for (final it in items)
          if (!rank.containsKey(it.name)) it,
      ];
    }
  }
  if (savedOrder == null || savedOrder.isEmpty) return ordered;
  final byName = <String, QuickCommandItem>{
    for (final it in ordered) it.name: it,
  };
  final out = <QuickCommandItem>[];
  for (final name in savedOrder) {
    final hit = byName.remove(name);
    if (hit != null) out.add(hit);
  }
  out.addAll(byName.values);
  return out;
}

/// 连接旧版宿主机（不支持 terminal.cheatsheet）或拉取尚未返回时的兜底常用命令列表。
QuickCommandsData fallbackQuickCommands(String agent, AppLocalizations l) {
  QuickCommandItem cmd(
    String name,
    String desc, {
    bool withSpace = false,
    bool warn = false,
  }) => QuickCommandItem(
    name: name,
    desc: desc,
    insert: withSpace ? '$name ' : name,
    warn: warn,
  );

  final commands = switch (agent) {
    'claude' => [
      cmd('/exit', l.quickCmdExitDesc),
      cmd('/compact', l.quickCmdCompactDesc, withSpace: true),
      cmd('/clear', l.quickCmdClearDesc, withSpace: true, warn: true),
      cmd('/model', l.quickCmdModelDesc, withSpace: true),
      cmd('/effort', l.quickCmdEffortDesc, withSpace: true),
      cmd('/plan', l.quickCmdPlanDesc, withSpace: true),
      cmd('/resume', l.quickCmdResumeDesc, withSpace: true),
      cmd('/diff', l.quickCmdDiffDesc),
    ],
    'codex' => [
      cmd('/quit', l.quickCmdExitDesc),
      cmd('/compact', l.quickCmdCompactDesc),
      cmd('/new', l.quickCmdNewDesc, warn: true),
      cmd('/model', l.quickCmdModelDesc, withSpace: true),
      cmd('/plan', l.quickCmdPlanDesc, withSpace: true),
      cmd('/resume', l.quickCmdResumeDesc, withSpace: true),
      cmd('/diff', l.quickCmdDiffDesc),
      cmd('/review', l.quickCmdReviewDesc, withSpace: true),
    ],
    'grok' => [
      cmd('/quit', l.quickCmdExitDesc),
      cmd('/compact', l.quickCmdCompactDesc),
      cmd('/new', l.quickCmdNewDesc, warn: true),
      cmd('/model', l.quickCmdModelDesc, withSpace: true),
      cmd('/effort', l.quickCmdEffortDesc, withSpace: true),
      cmd('/plan', l.quickCmdPlanDesc, withSpace: true),
      cmd('/resume', l.quickCmdResumeDesc, withSpace: true),
      cmd('/tasks', l.quickCmdTasksDesc),
    ],
    'antigravity' => [
      cmd('/exit', l.quickCmdExitDesc),
      cmd('/clear', l.quickCmdClearDesc, warn: true),
      cmd('/model', l.quickCmdModelDesc),
      cmd('/effort', l.quickCmdEffortDesc, withSpace: true),
      cmd('/resume', l.quickCmdResumeDesc),
      cmd('/context', l.quickCmdContextDesc),
      cmd('/usage', l.quickCmdUsageDesc),
      cmd('/skills', l.quickCmdSkillsDesc),
    ],
    'opencode' => [
      cmd('/exit', l.quickCmdExitDesc),
      cmd('/compact', l.quickCmdCompactDesc),
      cmd('/new', l.quickCmdNewDesc, warn: true),
      cmd('/models', l.quickCmdModelDesc),
      cmd('/sessions', l.quickCmdResumeDesc),
    ],
    _ => const <QuickCommandItem>[],
  };
  return QuickCommandsData(agent: agent, commands: commands);
}

typedef QuickCommandsLoader = Future<QuickCommandsData?> Function();

Future<QuickCommandsData?> fetchQuickCommands(
  PhoneRpc rpc, {
  required String terminalId,
  required String agent,
}) async {
  try {
    final res = await rpc.call('terminal.cheatsheet', {
      'terminal': terminalId,
      'agent': agent,
    });
    return QuickCommandsData.fromJson(res, agent: agent);
  } catch (_) {
    return null;
  }
}

/// 终端快捷命令底部抽屉：拖动手柄下方为「命令 / 技能 / 片段」三栏切换，
/// 命令与技能支持长按排序并按 agent 持久化；片段页签复用统一常用片段交互（支持填入与直发）。
Future<QuickPanelResult?> showQuickCommandsSheet(
  BuildContext context, {
  required PosseAppModel model,
  required String terminalId,
  required String agent,
  bool allowSend = true,
  QuickCommandsData? initialData,
  QuickCommandsLoader? load,
}) {
  final l = context.l10n;
  final seed = initialData ?? fallbackQuickCommands(agent, l);
  final loader =
      load ??
      () {
        final rpc = model.rpc;
        if (rpc == null) return Future<QuickCommandsData?>.value(null);
        return fetchQuickCommands(rpc, terminalId: terminalId, agent: agent);
      };
  return showModalBottomSheet<QuickPanelResult>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    builder: (sheet) => SizedBox(
      height: MediaQuery.sizeOf(sheet).height * 0.72,
      child: _QuickCommandsSheet(
        model: model,
        agent: agent,
        allowSend: allowSend,
        initialData: seed,
        load: loader,
      ),
    ),
  );
}

enum _QuickPanelTab {
  snippets('snippets'),
  commands('commands'),
  skills('skills');

  const _QuickPanelTab(this.id);
  final String id;

  static _QuickPanelTab fromId(String id) => switch (id) {
    'commands' => _QuickPanelTab.commands,
    'skills' => _QuickPanelTab.skills,
    _ => _QuickPanelTab.snippets,
  };
}

class _QuickCommandsSheet extends StatefulWidget {
  const _QuickCommandsSheet({
    required this.model,
    required this.agent,
    required this.allowSend,
    required this.initialData,
    required this.load,
  });

  final PosseAppModel model;
  final String agent;
  final bool allowSend;
  final QuickCommandsData initialData;
  final QuickCommandsLoader load;

  @override
  State<_QuickCommandsSheet> createState() => _QuickCommandsSheetState();
}

class _QuickCommandsSheetState extends State<_QuickCommandsSheet> {
  late QuickCommandsData _data = widget.initialData;
  QuickCommandsData? _pendingFresh;
  late _QuickPanelTab _tab = _QuickPanelTab.fromId(
    normalizeQuickPanelTabOrder(widget.model.settings.quickPanelTabOrder).first,
  );
  var _dragging = false;
  var _dragToken = 0;
  int? _dragTabFrom, _dragTabTarget;
  bool get _draggingTabs => _dragTabFrom != null;
  var _tabDragToken = 0;

  @override
  void initState() {
    super.initState();
    unawaited(_refresh());
  }

  Future<void> _refresh() async {
    final fresh = await widget.load();
    if (!mounted || fresh == null) return;
    if (fresh.commands.isEmpty && fresh.skills.isEmpty) return;
    // 拖拽排序与落位动画期间先暂存回包，避免重建触发 Overlay GlobalKey 冲突或索引错位。
    if (_dragging) {
      _pendingFresh = fresh;
      return;
    }
    setState(() => _data = fresh);
  }

  /// 在拖拽浮层真正从 Overlay 退场后解冻状态并应用暂存回包。
  void _releaseDrag(int token) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || token != _dragToken) return;
      _dragging = false;
      final pending = _pendingFresh;
      _pendingFresh = null;
      if (pending != null) {
        setState(() => _data = pending);
      }
    });
  }

  String get _orderKey => quickCommandOrderKey(
    widget.agent,
    skills: _tab == _QuickPanelTab.skills,
  );

  void _saveOrder(List<QuickCommandItem> next) {
    final key = _orderKey;
    final names = [for (final it in next) it.name];
    widget.model.updateSettings((s) {
      s.quickCommandOrder = Map<String, List<String>>.of(s.quickCommandOrder)
        ..[key] = names;
    });
  }

  void _resetOrder() {
    final key = _orderKey;
    widget.model.updateSettings((s) {
      final next = Map<String, List<String>>.of(s.quickCommandOrder)
        ..remove(key);
      s.quickCommandOrder = next;
    });
  }

  void _saveTabOrder(List<_QuickPanelTab> next) {
    final ids = normalizeQuickPanelTabOrder([for (final t in next) t.id]);
    widget.model.updateSettings((s) {
      s.quickPanelTabOrder = ids;
      s.quickPanelTabHintDismissed = true;
    });
  }

  void _dismissTabHint() {
    widget.model.updateSettings((s) => s.quickPanelTabHintDismissed = true);
  }

  void _releaseTabDrag(int token) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || token != _tabDragToken) return;
      if (_draggingTabs) setState(() => _dragTabFrom = _dragTabTarget = null);
    });
  }

  @override
  Widget build(BuildContext context) {
    return ListenableBuilder(
      listenable: widget.model,
      builder: (context, _) {
        final c = PosseColors.of(context);
        final l = context.l10n;
        final saved = widget.model.settings.quickCommandOrder;
        final tabOrder = [
          for (final id in normalizeQuickPanelTabOrder(
            widget.model.settings.quickPanelTabOrder,
          ))
            _QuickPanelTab.fromId(id),
        ];
        final cmdItems = orderQuickCommands(
          _data.commands,
          agent: widget.agent,
          skills: false,
          savedOrder: saved[quickCommandOrderKey(widget.agent, skills: false)],
        );
        final skillItems = orderQuickCommands(
          _data.skills,
          agent: widget.agent,
          skills: true,
          savedOrder: saved[quickCommandOrderKey(widget.agent, skills: true)],
        );
        final isSkills = _tab == _QuickPanelTab.skills;
        final shown = isSkills ? skillItems : cmdItems;
        final snippetsCount =
            (widget.model.snippetsLoaded || widget.model.snippets.isNotEmpty)
            ? widget.model.snippets.length
            : defaultPromptSnippets(l).length;
        final hasCustom = (saved[_orderKey]?.isNotEmpty ?? false);
        final bottomInset = MediaQuery.paddingOf(context).bottom;
        final showTabHint = !widget.model.settings.quickPanelTabHintDismissed;
        final previewFirst = switch ((_dragTabFrom, _dragTabTarget)) {
          (final f?, 0) => tabOrder[f],
          (0, final t?) when t > 0 => tabOrder[1],
          _ => tabOrder.first,
        };

        String labelOf(_QuickPanelTab t) => switch (t) {
          _QuickPanelTab.snippets => l.quickCommandsTabSnippets,
          _QuickPanelTab.commands => l.quickCommandsTabCommands,
          _QuickPanelTab.skills => l.quickCommandsTabSkills,
        };

        final content = Column(
          children: [
            Padding(
              padding: EdgeInsets.fromLTRB(12, 0, 12, showTabHint ? 8 : 10),
              child: _TabSwitcher(
                order: tabOrder,
                tab: _tab,
                dragging: _draggingTabs,
                commandsLabel: l.quickCommandsTabCommands,
                skillsLabel: l.quickCommandsTabSkills,
                snippetsLabel: l.quickCommandsTabSnippets,
                commandsCount: cmdItems.length,
                skillsCount: skillItems.length,
                snippetsCount: snippetsCount,
                onChanged: (next) {
                  if (_dragging || _draggingTabs || next == _tab) return;
                  setState(() => _tab = next);
                },
                onDragStart: (from) {
                  _tabDragToken++;
                  HapticFeedback.mediumImpact();
                  setState(() => _dragTabFrom = _dragTabTarget = from);
                },
                currentDragToken: () => _tabDragToken,
                onDragDispose: _releaseTabDrag,
                onReorder: (from, to) {
                  _dragTabTarget = null;
                  if (from == to ||
                      from < 0 ||
                      from >= tabOrder.length ||
                      to < 0 ||
                      to >= tabOrder.length) {
                    return;
                  }
                  final next = List<_QuickPanelTab>.of(tabOrder);
                  next.insert(to, next.removeAt(from));
                  _saveTabOrder(next);
                },
              ),
            ),
            if (showTabHint)
              Padding(
                padding: const EdgeInsets.fromLTRB(12, 0, 12, 10),
                child: Container(
                  key: const Key('quick-commands-tab-hint'),
                  padding: const EdgeInsets.fromLTRB(12, 6, 6, 6),
                  decoration: BoxDecoration(
                    color: _draggingTabs ? c.soft(c.accent) : c.card,
                    borderRadius: BorderRadius.circular(Rd.input),
                    border: Border.all(color: _draggingTabs ? c.tint : c.line),
                  ),
                  child: Row(
                    children: [
                      Expanded(
                        child: Text(
                          _draggingTabs
                              ? l.quickCommandsTabOrderLive(
                                  labelOf(previewFirst),
                                )
                              : l.quickCommandsTabOrderHint,
                          style: TextStyle(
                            fontSize: Fs.small,
                            color: _draggingTabs ? c.accent : c.muted,
                          ),
                        ),
                      ),
                      if (!_draggingTabs)
                        Semantics(
                          button: true,
                          label: l.quickCommandsDismissHint,
                          child: GestureDetector(
                            key: const Key('quick-commands-tab-hint-close'),
                            behavior: HitTestBehavior.opaque,
                            onTap: _dismissTabHint,
                            child: Padding(
                              padding: const EdgeInsets.all(4),
                              child: ReiconView(
                                Reicons.close,
                                size: Ic.inline,
                                color: c.faint,
                              ),
                            ),
                          ),
                        ),
                      const SizedBox(height: Ic.inline + 8), // 同关闭钮高，防跳动
                    ],
                  ),
                ),
              ),
            Divider(height: 1, thickness: 1, color: c.line),
            Expanded(
              child: _tab == _QuickPanelTab.snippets
                  ? SnippetsPanelBody(
                      model: widget.model,
                      allowSend: widget.allowSend,
                      headerPadding: const EdgeInsets.fromLTRB(12, 10, 12, 8),
                      listPadding: EdgeInsets.fromLTRB(
                        12,
                        2,
                        12,
                        bottomInset + 12,
                      ),
                      onPick: (res) => Navigator.of(context).pop(
                        QuickPanelResult(
                          text: res.text,
                          send: res.send,
                          isSnippet: true,
                        ),
                      ),
                    )
                  : shown.isEmpty
                  ? Center(
                      child: Padding(
                        padding: EdgeInsets.fromLTRB(
                          24,
                          24,
                          24,
                          bottomInset + 24,
                        ),
                        child: Text(
                          isSkills
                              ? l.quickCommandsEmptySkills
                              : l.quickCommandsEmptyCommands,
                          style: TextStyle(
                            fontSize: Fs.body,
                            color: c.muted,
                          ),
                        ),
                      ),
                    )
                  : ReorderableListView.builder(
                      key: ValueKey(_tab),
                      // 不放底部固定栏，让列表内容直接滚动延伸到安全区，末尾留出 bottomInset 避让 Home Indicator
                      padding: EdgeInsets.fromLTRB(12, 8, 12, bottomInset + 12),
                      buildDefaultDragHandles: false,
                      itemCount: shown.length,
                      footer: hasCustom
                          ? Padding(
                              padding: const EdgeInsets.only(top: 10),
                              child: Center(
                                child: Semantics(
                                  button: true,
                                  child: GestureDetector(
                                    key: const Key(
                                      'quick-commands-reset-order',
                                    ),
                                    behavior: HitTestBehavior.opaque,
                                    onTap: _resetOrder,
                                    child: Padding(
                                      padding: const EdgeInsets.symmetric(
                                        horizontal: 12,
                                        vertical: 6,
                                      ),
                                      child: Text(
                                        l.quickCommandsResetOrder,
                                        style: TextStyle(
                                          fontSize: Fs.small,
                                          fontWeight: Fw.medium,
                                          color: c.accent,
                                        ),
                                      ),
                                    ),
                                  ),
                                ),
                              ),
                            )
                          : null,
                      onReorderStart: (_) {
                        _dragToken++;
                        _dragging = true;
                      },
                      proxyDecorator: (child, _, _) {
                        final token = _dragToken;
                        return _DragProxyLife(
                          onDispose: () => _releaseDrag(token),
                          child: Material(
                            color: c.raised,
                            shadowColor: PosseColors.lift,
                            elevation: 6,
                            borderRadius: BorderRadius.circular(Rd.input),
                            child: child,
                          ),
                        );
                      },
                      onReorderItem: (from, to) {
                        if (from == to ||
                            from < 0 ||
                            from >= shown.length ||
                            to < 0 ||
                            to >= shown.length) {
                          return;
                        }
                        final next = List<QuickCommandItem>.of(shown);
                        next.insert(to, next.removeAt(from));
                        _saveOrder(next);
                      },
                      itemBuilder: (context, i) {
                        final item = shown[i];
                        return ReorderableDelayedDragStartListener(
                          key: ValueKey('${isSkills ? 's' : 'c'}:${item.name}'),
                          index: i,
                          child: _QuickCommandRow(
                            item: item,
                            index: i,
                            first: i == 0,
                            last: i == shown.length - 1,
                            showSkillBadge: isSkills,
                            onTap: () => Navigator.of(
                              context,
                            ).pop(QuickPanelResult(text: item.insert)),
                          ),
                        );
                      },
                    ),
            ),
          ],
        );
        return Stack(
          children: [
            Listener(
              onPointerMove: (e) {
                final w = (context.size?.width ?? 0) - 28;
                if (_dragTabTarget == null || w <= 0) return;
                final n = tabOrder.length;
                final to = ((e.localPosition.dx - 15) * n ~/ w).clamp(0, n - 1);
                if (_dragTabTarget != to) setState(() => _dragTabTarget = to);
              },
              child: content,
            ),
            if (_dragTabTarget != null && !showTabHint)
              Positioned(
                left: 12,
                right: 12,
                top: 57, // 38(_TabSwitcher) + 10(padding) + 1(Divider) + 8(gap)
                child: IgnorePointer(
                  child: Container(
                    key: const Key('quick-commands-tab-hint'),
                    padding: const EdgeInsets.fromLTRB(12, 8, 12, 8),
                    decoration: BoxDecoration(
                      color: c.raised,
                      borderRadius: BorderRadius.circular(Rd.input),
                      border: Border.all(color: c.accent),
                      boxShadow: kElevationToShadow[4],
                    ),
                    child: Text(
                      l.quickCommandsTabOrderLive(labelOf(previewFirst)),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(fontSize: Fs.small, color: c.accent),
                    ),
                  ),
                ),
              ),
          ],
        );
      },
    );
  }
}

class _DragProxyLife extends StatefulWidget {
  const _DragProxyLife({required this.onDispose, required this.child});

  final VoidCallback onDispose;
  final Widget child;

  @override
  State<_DragProxyLife> createState() => _DragProxyLifeState();
}

class _DragProxyLifeState extends State<_DragProxyLife> {
  @override
  void dispose() {
    widget.onDispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => widget.child;
}

class _TabSwitcher extends StatelessWidget {
  const _TabSwitcher({
    required this.order,
    required this.tab,
    required this.dragging,
    required this.commandsLabel,
    required this.skillsLabel,
    required this.snippetsLabel,
    required this.commandsCount,
    required this.skillsCount,
    required this.snippetsCount,
    required this.onChanged,
    required this.onDragStart,
    required this.currentDragToken,
    required this.onDragDispose,
    required this.onReorder,
  });

  final List<_QuickPanelTab> order;
  final _QuickPanelTab tab;
  final bool dragging;
  final String commandsLabel;
  final String skillsLabel;
  final String snippetsLabel;
  final int commandsCount;
  final int skillsCount;
  final int snippetsCount;
  final ValueChanged<_QuickPanelTab> onChanged;
  final ValueChanged<int> onDragStart;
  final int Function() currentDragToken;
  final ValueChanged<int> onDragDispose;
  final void Function(int from, int to) onReorder;

  Key _tabKey(_QuickPanelTab t) => switch (t) {
    _QuickPanelTab.snippets => const Key('quick-commands-tab-snippets'),
    _QuickPanelTab.commands => const Key('quick-commands-tab-commands'),
    _QuickPanelTab.skills => const Key('quick-commands-tab-skills'),
  };

  String _tabLabel(_QuickPanelTab t) => switch (t) {
    _QuickPanelTab.snippets => snippetsLabel,
    _QuickPanelTab.commands => commandsLabel,
    _QuickPanelTab.skills => skillsLabel,
  };

  int _tabCount(_QuickPanelTab t) => switch (t) {
    _QuickPanelTab.snippets => snippetsCount,
    _QuickPanelTab.commands => commandsCount,
    _QuickPanelTab.skills => skillsCount,
  };

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);

    return Container(
      padding: const EdgeInsets.all(2),
      decoration: BoxDecoration(
        color: c.fill,
        borderRadius: BorderRadius.circular(Rd.input),
        border: Border.all(color: dragging ? c.accent : Colors.transparent),
      ),
      child: LayoutBuilder(
        builder: (context, constraints) {
          const gap = 2.0;
          final count = order.length;
          final itemWidth =
              ((constraints.maxWidth - gap * (count - 1)) / count).clamp(
                48.0,
                double.infinity,
              );
          return SizedBox(
            height: 32,
            child: ReorderableListView.builder(
              scrollDirection: Axis.horizontal,
              physics: const NeverScrollableScrollPhysics(),
              buildDefaultDragHandles: false,
              itemCount: count,
              onReorderStart: onDragStart,
              proxyDecorator: (child, _, _) {
                final token = currentDragToken();
                return _DragProxyLife(
                  onDispose: () => onDragDispose(token),
                  child: Material(
                    color: c.raised,
                    shadowColor: PosseColors.lift,
                    elevation: 6,
                    borderRadius: BorderRadius.circular(Rd.button),
                    child: child,
                  ),
                );
              },
              onReorderItem: onReorder,
              itemBuilder: (context, i) {
                final t = order[i];
                final active = tab == t;
                final hasGap = i < count - 1;
                return ReorderableDelayedDragStartListener(
                  key: ValueKey('tab:${t.id}'),
                  index: i,
                  child: SizedBox(
                    width: itemWidth + (hasGap ? gap : 0),
                    child: Padding(
                      padding: hasGap
                          ? const EdgeInsets.only(right: gap)
                          : EdgeInsets.zero,
                      child: Semantics(
                        button: true,
                        selected: active,
                        child: GestureDetector(
                          key: _tabKey(t),
                          behavior: HitTestBehavior.opaque,
                          onTap: () => onChanged(t),
                          child: Container(
                            padding: const EdgeInsets.symmetric(horizontal: 6),
                            decoration: BoxDecoration(
                              color: active ? c.card : Colors.transparent,
                              borderRadius: BorderRadius.circular(Rd.button),
                            ),
                            child: Row(
                              mainAxisAlignment: MainAxisAlignment.center,
                              children: [
                                ReiconView(
                                  Reicons.dragHandle,
                                  size: Ic.glyph,
                                  color: c.faint,
                                ),
                                const SizedBox(width: 2),
                                Flexible(
                                  child: Text(
                                    _tabLabel(t),
                                    maxLines: 1,
                                    overflow: TextOverflow.ellipsis,
                                    style: TextStyle(
                                      fontSize: Fs.body,
                                      fontWeight: Fw.medium,
                                      color: active ? c.accent : c.muted,
                                    ),
                                  ),
                                ),
                                const SizedBox(width: 4),
                                Text(
                                  '${_tabCount(t)}',
                                  style: TextStyle(
                                    fontSize: Fs.small,
                                    color: active ? c.accent : c.faint,
                                    fontFeatures: const [
                                      FontFeature.tabularFigures(),
                                    ],
                                  ),
                                ),
                              ],
                            ),
                          ),
                        ),
                      ),
                    ),
                  ),
                );
              },
            ),
          );
        },
      ),
    );
  }
}

class _QuickCommandRow extends StatelessWidget {
  const _QuickCommandRow({
    required this.item,
    required this.index,
    required this.first,
    required this.last,
    required this.showSkillBadge,
    required this.onTap,
  });

  final QuickCommandItem item;
  final int index;
  final bool first;
  final bool last;
  final bool showSkillBadge;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final radius = BorderRadius.vertical(
      top: first ? const Radius.circular(Rd.card) : Radius.zero,
      bottom: last ? const Radius.circular(Rd.card) : Radius.zero,
    );
    return DecoratedBox(
      decoration: BoxDecoration(
        color: c.card,
        borderRadius: radius,
        border: Border(
          top: first ? BorderSide(color: c.line) : BorderSide.none,
          left: BorderSide(color: c.line),
          right: BorderSide(color: c.line),
          bottom: BorderSide(color: c.line),
        ),
      ),
      child: Material(
        color: Colors.transparent,
        borderRadius: radius,
        child: InkWell(
          borderRadius: radius,
          onTap: onTap,
          child: Padding(
            padding: const EdgeInsets.fromLTRB(12, 10, 6, 10),
            child: Row(
              children: [
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Row(
                        children: [
                          Flexible(
                            child: Text(
                              item.name,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: mono(
                                Fs.body,
                                color: item.warn ? c.danger : c.text,
                              ).copyWith(fontWeight: Fw.medium),
                            ),
                          ),
                          if (item.args.isNotEmpty) ...[
                            const SizedBox(width: 6),
                            Flexible(
                              child: Text(
                                item.args,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: mono(Fs.small, color: c.faint),
                              ),
                            ),
                          ],
                          if (showSkillBadge) ...[
                            const SizedBox(width: 6),
                            Container(
                              padding: const EdgeInsets.symmetric(
                                horizontal: 6,
                                vertical: 2,
                              ),
                              decoration: BoxDecoration(
                                color: c.fill,
                                borderRadius: BorderRadius.circular(Rd.small),
                              ),
                              child: Text(
                                item.builtin
                                    ? l.quickCommandsSkillBuiltin
                                    : l.quickCommandsSkillWorkspace,
                                style: TextStyle(
                                  fontSize: Fs.tiny,
                                  color: c.muted,
                                ),
                              ),
                            ),
                          ],
                        ],
                      ),
                      if (item.desc.isNotEmpty) ...[
                        const SizedBox(height: 2),
                        Text(
                          item.desc,
                          maxLines: 2,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: Fs.small,
                            height: Lh.body,
                            color: c.muted,
                          ),
                        ),
                      ],
                    ],
                  ),
                ),
                ReorderableDragStartListener(
                  index: index,
                  child: Padding(
                    padding: const EdgeInsets.all(6),
                    child: ReiconView(
                      Reicons.dragHandle,
                      size: Ic.small,
                      color: c.faint,
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
