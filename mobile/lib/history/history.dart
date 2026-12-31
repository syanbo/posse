import 'dart:async';

import 'package:flutter/material.dart';

import '../app_state.dart';
import '../chat/anchor.dart';
import '../chat/chat.dart';
import '../chat/merge.dart';
import '../chat/transcript.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../workspace/models.dart';
import '../workspace/session_actions.dart';
import '../workspace/workspace.dart';
import 'models.dart';
import '../ui/reicon.dart';

/// 电脑上的会话历史：顶上搜索和按 agent 筛选，下面按时间或文件夹分组。照桌面的历史页，只读；点开看对话，
/// 底部"在电脑上继续"让电脑在这个会话的目录里开终端接着聊。
class HistoryScreen extends StatefulWidget {
  const HistoryScreen({super.key, required this.model, this.cwd});

  final PosseAppModel model;

  /// 只列这个目录（含子目录）里的会话。给了时是项目详情里的一页：没有顶栏，搜索框在列表上面，
  /// 只按时间分组。
  final String? cwd;

  @override
  State<HistoryScreen> createState() => _HistoryScreenState();
}

class _HistoryScreenState extends State<HistoryScreen> {
  final _query = TextEditingController();
  Timer? _debounce;
  List<HistorySession> _sessions = const [];
  var _loading = true;
  String? _error;

  /// 搜索没有同时含所有词的结果，列的是含任一词的。
  var _any = false;

  /// 每次查询加一，只认最后一次的结果。
  var _seq = 0;

  /// 选中的 agent 筛选（空串为全部），按名称记录避免电脑端重排顺序时跳选。
  var _agent = '';

  /// 用户点过的分组展开状态，按组名记；没点过的只展开第一组。换筛选或分组方式时清空。
  final _open = <String, bool>{};

  void _onModelChanged() {
    if (mounted) setState(() {});
  }

  @override
  void initState() {
    super.initState();
    widget.model.addListener(_onModelChanged);
    unawaited(widget.model.refreshAgents());
    unawaited(_load());
  }

  @override
  void dispose() {
    widget.model.removeListener(_onModelChanged);
    _debounce?.cancel();
    _query.dispose();
    super.dispose();
  }

  Future<void> _load() async {
    final seq = ++_seq;
    final rpc = widget.model.rpc;
    if (rpc == null) {
      // initState 同步阶段不可访问 context.l10n（dependOnInheritedWidget），延后到微任务等挂载完成。
      await Future<void>.microtask(() {});
      if (!mounted || seq != _seq || widget.model.rpc != null) return;
      setState(() {
        _loading = false;
        _error = context.l10n.errorNotConnected;
      });
      return;
    }
    setState(() => _loading = true);
    final q = _query.text.trim();
    final agent = _agent;
    final cwd = widget.cwd;
    try {
      final result = q.isEmpty
          ? await rpc.call('history.list', {
              'agent': agent,
              'cwd': ?cwd,
              'limit': 0, // 不截断，分组条数和电脑上的总会话数一致
            })
          : await rpc.call('history.search', {
              'query': q,
              'agent': agent,
              'cwd': ?cwd,
              'limit': 100,
            });
      if (!mounted || seq != _seq) return;
      await routeSettled(context);
      if (!mounted || seq != _seq) return;
      setState(() {
        _sessions = parseHistory(result);
        _any = result['any'] == true;
        _error = null;
        _loading = false;
      });
    } catch (e) {
      if (!mounted || seq != _seq) return;
      setState(() {
        _loading = false;
        _error = e is RpcException && e.missingMethod
            ? context.l10n.historyOldPosse
            : friendlyError(e, context.l10n);
      });
    }
  }

  void _onQuery(String _) {
    _debounce?.cancel();
    _debounce = Timer(const Duration(milliseconds: 300), _load);
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final now = DateTime.now();
    final searching = _query.text.trim().isNotEmpty;
    // 项目详情里的会话都在同一个目录，不按文件夹分
    final byFolder =
        widget.cwd == null && widget.model.settings.historyByFolder;
    final groups = byFolder
        ? groupHistoryByFolder(context.l10n, _sessions, [
            for (final w in widget.model.worktrees)
              (w.path, w.isChat ? context.l10n.homeDrafts : w.repo),
          ])
        : groupHistory(context.l10n, _sessions, now);
    final agent = _agent;
    if (widget.cwd != null) {
      return Column(
        children: [
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: _searchField(),
          ),
          Expanded(child: _body(c, searching, groups, agent, now)),
        ],
      );
    }
    return Scaffold(
      // 顶栏：返回、搜索框、分组方式。筛选只留一行 agent 小标签，不用两条整宽的分段
      appBar: AppBar(
        titleSpacing: 0,
        title: _searchField(),
        actions: [
          // 和桌面一样：分组方式记住；图标是现在的分组，点一下换另一种。搜索结果按相关度排、不分组
          IconButton(
            tooltip: byFolder
                ? context.l10n.historyByFolderTip
                : context.l10n.historyByTimeTip,
            onPressed: searching
                ? null
                : () {
                    widget.model.updateSettings(
                      (s) => s.historyByFolder = !byFolder,
                    );
                    setState(_open.clear);
                  },
            icon: ReiconView(
              byFolder ? Reicons.folder : Reicons.clock,
              size: Ic.button,
              color: searching ? c.faint : c.text,
            ),
          ),
          const SizedBox(width: 6),
        ],
      ),
      body: SideSafe(child: _body(c, searching, groups, agent, now)),
    );
  }

  Widget _searchField() {
    return PosseSearchField(
      controller: _query,
      hintText: context.l10n.historySearchHint,
      // 已有结果时重读，转圈放在搜索框里，不挤动下面的列表
      loading: _loading && _sessions.isNotEmpty,
      onChanged: _onQuery,
      onSubmitted: (_) {
        _debounce?.cancel();
        unawaited(_load());
      },
      onClear: () {
        _debounce?.cancel();
        _query.clear();
        unawaited(_load());
      },
    );
  }

  Widget _body(
    PosseColors c,
    bool searching,
    List<(String, List<HistorySession>)> groups,
    String agent,
    DateTime now,
  ) {
    return Column(
      children: [
        // 写得下时铺满一行、两端对齐，窄屏写不下再横着滑
        Padding(
          // 工作区页里和分段、搜索框之间隔 12；下面的组名行自带 6 的上内边距，合起来也是 12
          padding: EdgeInsets.fromLTRB(0, widget.cwd == null ? 4 : 12, 0, 6),
          child: LayoutBuilder(
            builder: (context, box) => SingleChildScrollView(
              scrollDirection: Axis.horizontal,
              // 和下面的卡片同宽：「全部」的底色左边贴卡片左边
              padding: const EdgeInsets.symmetric(horizontal: 16),
              child: ConstrainedBox(
                constraints: BoxConstraints(minWidth: box.maxWidth - 32),
                child: Row(
                  mainAxisAlignment: MainAxisAlignment.spaceBetween,
                  children: [
                    for (final ag in orderedHistoryAgents(widget.model.agents))
                      _AgentChip(
                        agent: ag,
                        selected: ag == _agent,
                        onTap: () {
                          if (ag == _agent) return;
                          _debounce?.cancel();
                          setState(() {
                            _agent = ag;
                            _open.clear();
                          });
                          unawaited(_load());
                        },
                      ),
                  ],
                ),
              ),
            ),
          ),
        ),
        if (_error != null) NoticeBar(_error!),
        if (searching && _any && _sessions.isNotEmpty)
          NoticeBar(context.l10n.historyAnyWordNotice),
        Expanded(
          child: _loading && _sessions.isEmpty
              ? const Center(child: PosseLoader())
              : _sessions.isEmpty && _error == null
              ? EmptyState(
                  icon: Reicons.clock,
                  text: searching
                      ? context.l10n.historyNoResults
                      : switch ((widget.cwd == null, agent.isEmpty)) {
                          (true, true) => context.l10n.historyEmptyComputer,
                          (true, false) =>
                            context.l10n.historyEmptyComputerAgent(
                              agentLabel(agent),
                            ),
                          (false, true) => context.l10n.historyEmptyFolder,
                          (false, false) =>
                            context.l10n.historyEmptyFolderAgent(
                              agentLabel(agent),
                            ),
                        },
                )
              : CustomScrollView(
                  keyboardDismissBehavior:
                      ScrollViewKeyboardDismissBehavior.onDrag,
                  physics: const BouncingScrollPhysics(
                    parent: AlwaysScrollableScrollPhysics(),
                  ),
                  slivers: [
                    // 搜索结果按相关度排，不分组
                    if (searching)
                      SliverSection(
                        inset: 52,
                        itemCount: _sessions.length,
                        itemBuilder: (context, i) =>
                            _row(context, _sessions[i], now),
                      )
                    else
                      for (final (i, (label, list)) in groups.indexed)
                        ..._group(context, label, list, i == 0, now),
                    const SliverToBoxAdapter(child: SizedBox(height: 24)),
                  ],
                ),
        ),
      ],
    );
  }

  /// 一组：可点的组名（条数和箭头），展开时下面是卡片。
  List<Widget> _group(
    BuildContext context,
    String label,
    List<HistorySession> list,
    bool first,
    DateTime now,
  ) {
    final c = PosseColors.of(context);
    final open = _open[label] ?? first;
    return [
      SliverPadding(
        padding: EdgeInsets.fromLTRB(16, 0, 16, open ? 0 : 12),
        sliver: SliverToBoxAdapter(
          child: InkWell(
            borderRadius: BorderRadius.circular(Rd.button),
            onTap: () => setState(() => _open[label] = !open),
            child: Padding(
              padding: const EdgeInsets.fromLTRB(4, 6, 2, 8),
              child: Row(
                children: [
                  Expanded(
                    child: Text(
                      label,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: Fs.small,
                        fontWeight: Fw.medium,
                        color: c.muted,
                      ),
                    ),
                  ),
                  Text(
                    '${list.length}',
                    style: TextStyle(
                      fontSize: Fs.small,
                      color: c.faint,
                      fontFeatures: const [FontFeature.tabularFigures()],
                    ),
                  ),
                  const SizedBox(width: 2),
                  AnimatedRotation(
                    turns: open ? 0.25 : 0,
                    duration: const Duration(milliseconds: 150),
                    child: ReiconView(
                      Reicons.chevronRight,
                      size: Ic.medium,
                      color: c.faint,
                    ),
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
      if (open)
        SliverSection(
          inset: 52,
          itemCount: list.length,
          itemBuilder: (context, i) => _row(context, list[i], now),
        ),
    ];
  }

  Widget _row(BuildContext context, HistorySession s, DateTime now) {
    final c = PosseColors.of(context);
    final where = [
      if (s.folder.isNotEmpty) s.folder,
      if (s.branch.isNotEmpty) s.branch,
    ].join(' · ');
    final tile = RowTile(
      chevron: false,
      leading: AgentTile(agent: s.agent, size: Ic.large),
      title: Text(
        s.title.isEmpty ? context.l10n.historyUntitled : s.title,
        maxLines: 1,
        overflow: TextOverflow.ellipsis,
      ),
      subtitle: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (s.snippet != null)
            Padding(
              padding: const EdgeInsets.only(bottom: 2),
              child: Text(
                s.snippet!,
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: Fs.small,
                  color: c.text,
                  height: Lh.code,
                ),
              ),
            ),
          Text(
            where,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(fontSize: Fs.small, color: c.muted),
          ),
        ],
      ),
      // 时间放在右边和箭头一起上下居中，不跟着副标题沉到底
      trailing: Text(
        historyTime(context.l10n, s.updatedAt, now, h24: use24Hour(context)),
        style: TextStyle(
          fontSize: Fs.small,
          color: c.faint,
          fontFeatures: const [FontFeature.tabularFigures()],
        ),
      ),
      onTap: () => Navigator.of(context).push(
        MaterialPageRoute<void>(
          builder: (_) => HistorySessionScreen(model: widget.model, session: s),
        ),
      ),
    );
    if (s.children.isEmpty) return tile;
    return Column(
      children: [
        tile,
        for (final child in s.children)
          Padding(
            padding: const EdgeInsets.only(left: 16),
            child: _row(context, child, now),
          ),
      ],
    );
  }
}

/// 一个历史会话的对话，只读。列表和对话页一样（往上翻自动读更早的），只有底部换成"在电脑上继续"（或固定休眠项的原地恢复）。
class HistorySessionScreen extends StatefulWidget {
  const HistorySessionScreen({
    super.key,
    required this.model,
    required this.session,
    this.parkedTab,
  });

  final PosseAppModel model;
  final HistorySession session;

  /// 非空时表示这是工作区里已固定休眠的会话：底部主按钮原地恢复该固定终端，保留原 ID 与固定状态。
  final SessionTab? parkedTab;

  @override
  State<HistorySessionScreen> createState() => _HistorySessionScreenState();
}

class _HistorySessionScreenState extends State<HistorySessionScreen> {
  final _window = ChatWindow();
  final _scroll = ScrollController();
  var _loading = false;
  var _earlierFailed = false;
  DateTime? _earlierRetryAt;
  var _autoBackfillPages = 0;
  var _resuming = false;
  String? _error;

  /// 查找休眠项在最新工作区列表里的实时记录；工作区已加载且该终端已不存在时返回 null（已被取消固定或关闭）。
  SessionTab? get _liveParkedTab {
    final parked = widget.parkedTab;
    if (parked == null) return null;
    final list = widget.model.tabs[parked.worktreeId];
    if (list == null) return parked;
    for (final tab in list) {
      if (tab.terminalId == parked.terminalId) return tab;
    }
    return null;
  }

  bool get _parkedRemoved => widget.parkedTab != null && _liveParkedTab == null;

  void _onModelChanged() {
    if (mounted) setState(() {});
  }

  @override
  void initState() {
    super.initState();
    if (widget.parkedTab != null) {
      widget.model.addListener(_onModelChanged);
    }
    _scroll.addListener(_onScroll);
    unawaited(_page(initial: true));
  }

  @override
  void didUpdateWidget(HistorySessionScreen oldWidget) {
    super.didUpdateWidget(oldWidget);
    final oldListening = oldWidget.parkedTab != null;
    final newListening = widget.parkedTab != null;
    if (oldListening && (!newListening || oldWidget.model != widget.model)) {
      oldWidget.model.removeListener(_onModelChanged);
    }
    if (newListening && (!oldListening || oldWidget.model != widget.model)) {
      widget.model.addListener(_onModelChanged);
    }
  }

  @override
  void dispose() {
    if (widget.parkedTab != null) {
      widget.model.removeListener(_onModelChanged);
    }
    _scroll.dispose();
    super.dispose();
  }

  void _onScroll() {
    _autoBackfillPages = 0;
    if (_scroll.hasClients && nearEarliest(_scroll.position)) {
      unawaited(_page());
    }
  }

  /// 内容不满一屏时没有滚动事件，读完一页如果还贴着顶部就继续往前读；封顶 2 页防万步工具单轮拉爆内存。
  void _pageIfAtTop() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted &&
          _scroll.hasClients &&
          _autoBackfillPages < 2 &&
          nearEarliest(_scroll.position)) {
        _autoBackfillPages++;
        unawaited(_page());
      }
    });
  }

  /// 读一页：按可见单位预算与回合边界读取（旧端忽略新字段并回落到 limit: 40）。
  Future<void> _page({bool initial = false, bool manual = false}) async {
    final rpc = widget.model.rpc;
    if (rpc == null || _loading) return;
    if (!initial && (!_window.hasMore || _window.beforeOffset == null)) return;
    if (!initial &&
        !manual &&
        _earlierRetryAt != null &&
        DateTime.now().isBefore(_earlierRetryAt!)) {
      return;
    }
    if (manual) {
      _earlierRetryAt = null;
      _autoBackfillPages = 0;
    }
    final s = widget.session;
    if (s.id.isEmpty) return;
    setState(() {
      _loading = true;
      if (!initial) _earlierFailed = false;
    });
    try {
      final page = await rpc.call('nativeChat.readSession', {
        'agent': s.agent,
        'sessionId': s.id,
        if (s.path.isNotEmpty) 'transcriptPath': s.path,
        'limit': 40,
        'units': initial ? 80 : 60,
        'maxRaw': initial ? 800 : 600,
        'alignTurn': true,
        if (!initial) 'beforeOffset': _window.beforeOffset,
      });
      if (!mounted) return;
      if (initial) await routeSettled(context);
      if (!mounted) return;
      final before = _window.messages.length;
      setState(() {
        _window.applyOlderPage(page);
        _earlierFailed = false;
        _earlierRetryAt = null;
        _error = null;
      });
      if (_window.messages.length > before) _pageIfAtTop();
    } catch (e) {
      if (mounted) {
        if (!initial) {
          _earlierRetryAt = DateTime.now().add(const Duration(seconds: 3));
        }
        setState(() {
          if (!initial) _earlierFailed = true;
          _error = friendlyError(e, context.l10n);
        });
      }
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  /// 让电脑在会话目录所在的工作区里开终端接着这个会话；固定休眠项则经显式 terminal.resume 原地恢复。
  Future<void> _resume() async {
    final parked = widget.parkedTab;
    if (parked != null) {
      final liveNow = _liveParkedTab;
      // 另一端已唤醒该会话时直接打开运行中的会话，不再重复发 terminal.resume。
      if (liveNow != null && !liveNow.parked) {
        openSession(context, widget.model, liveNow, direct: true, replace: true);
        return;
      }
      if (liveNow == null || _resuming) return;
      setState(() {
        _resuming = true;
        _error = null;
      });
      final err = await resumeParkedSession(
        widget.model,
        liveNow,
        context.l10n,
      );
      if (!mounted) return;
      setState(() => _resuming = false);
      if (err != null) {
        setState(() => _error = err);
        return;
      }
      final live = _liveParkedTab ?? liveNow;
      openSession(context, widget.model, live, direct: true, replace: true);
      return;
    }
    final rpc = widget.model.rpc;
    if (rpc == null || _resuming) return;
    setState(() => _resuming = true);
    final messenger = ScaffoldMessenger.of(context);
    final l = context.l10n;
    try {
      final params = <String, Object?>{
        'session': widget.session.id,
        if (widget.session.path.isNotEmpty) 'path': widget.session.path,
      };
      Map<String, Object?> res;
      try {
        res = await rpc.call('history.resume', params);
      } on RpcException catch (error) {
        if (error.code != 'workspace_required' &&
            !(error.code == 'bad_request' && widget.session.cwd.isEmpty)) {
          rethrow;
        }
        final model = widget.model;
        if (!mounted || !identical(rpc, model.rpc)) return;
        if (model.worktrees.isEmpty) await model.refreshWorktrees();
        if (!mounted || !identical(rpc, model.rpc)) return;
        if (model.worktrees.isEmpty) {
          setState(() => _error = l.homeNoWorkspaces);
          return;
        }
        final workspace = await showWorkspacePicker(context, model.worktrees);
        if (workspace == null || !mounted || !identical(rpc, model.rpc)) return;
        res = await rpc.call('history.resume', {
          ...params,
          'workspace': workspace.id.split('::').last,
        });
      }
      if (!mounted || !identical(rpc, widget.model.rpc)) return;
      setState(() => _error = null);
      final terminal = res['terminal'] as String? ?? '';
      final worktree = res['worktree'] as String? ?? '';
      messenger.showSnackBar(
        SnackBar(
          content: Text(
            res['alreadyOpen'] == true
                ? l.historyAlreadyOpen
                : l.historyResumed,
          ),
          action: SnackBarAction(
            label: l.historyViewOnPhone,
            onPressed: () => unawaited(_open(worktree, terminal)),
          ),
        ),
      );
    } catch (e) {
      if (mounted && identical(rpc, widget.model.rpc)) {
        setState(() => _error = friendlyError(e, context.l10n));
      }
    } finally {
      if (mounted) setState(() => _resuming = false);
    }
  }

  /// 打开电脑上刚开的那个会话。新终端要等下一次刷新才出现在列表里，最多等几秒。
  Future<void> _open(String worktree, String terminal) async {
    final model = widget.model;
    for (var i = 0; i < 6; i++) {
      await model.refreshWorktrees();
      final tab = (model.tabs[worktree] ?? const <SessionTab>[])
          .where((t) => t.terminalId == terminal)
          .firstOrNull;
      if (tab != null) {
        if (mounted) openSession(context, model, tab);
        return;
      }
      await Future<void>.delayed(const Duration(milliseconds: 500));
    }
    if (mounted) setState(() => _error = context.l10n.historyNotYetOpen);
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final s = widget.session;
    final liveTab = _liveParkedTab;
    final displayTab = liveTab ?? widget.parkedTab;
    final isParked = liveTab?.parked ?? false;
    final titleText = displayTab != null
        ? cleanTitle(displayTab.title)
        : (s.title.isEmpty ? context.l10n.historyUntitled : s.title);
    final entries = _foldThinking(foldTranscript(_window.messages).toList());
    final entryKeys = transcriptKeys(entries);
    // 和对话页一样按身份认行：读进更早的一页时，展开着的工具组不会错配到别的行上
    final rowKeys = <String>[
      for (var i = entries.length - 1; i >= 0; i--) entryKeys[i],
      if (_window.hasMore) 'earlier',
    ];
    final rowIndex = {for (var i = 0; i < rowKeys.length; i++) rowKeys[i]: i};
    return Scaffold(
      backgroundColor: Theme.of(context).scaffoldBackgroundColor,
      appBar: AppBar(
        titleSpacing: 0,
        title: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            Row(
              children: [
                AgentTile(
                  agent: s.agent,
                  size: Ic.medium,
                  pinned: displayTab?.pinned == true,
                  parked: isParked,
                  lark: displayTab?.lark == true,
                ),
                const SizedBox(width: 6),
                Expanded(
                  child: Text(
                    titleText,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontSize: Fs.title,
                      fontWeight: Fw.bold,
                      color: c.text,
                    ),
                  ),
                ),
              ],
            ),
            const SizedBox(height: 2),
            Text(
              s.cwd,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(fontSize: Fs.small, color: c.muted),
            ),
          ],
        ),
        actions: [
          if (displayTab != null)
            IconButton(
              tooltip: context.l10n.commonMore,
              icon: const ReiconView(Reicons.more),
              onPressed: () async {
                final nav = Navigator.of(context);
                final openedRpc = widget.model.rpc;
                final opened = _liveParkedTab ?? displayTab;
                final openedRemoved = _parkedRemoved;
                final resumeCmd = historyResumeCommand(s);
                final action = await showSessionMore(
                  context,
                  tab: opened,
                  showOpen: opened.parked,
                  ended: openedRemoved,
                  supportsPin: widget.model.supportsPin,
                  supportsRename: widget.model.supportsRename,
                  supportsRestart:
                      !opened.parked && widget.model.supportsRestart,
                  restarting: widget.model.isRestarting(opened.terminalId),
                  resumeCommand: resumeCmd,
                );
                if (action == null || !mounted) return;
                final current = _liveParkedTab ?? opened;
                if (action == 'copyResume') {
                  if (resumeCmd != null) {
                    await copySessionText(this.context, resumeCmd);
                  }
                  return;
                }
                if (action == 'copySessionId' ||
                    action == 'copyRef' ||
                    action == 'copyTerminalId' ||
                    action == 'copyTaskId') {
                  await handleSessionMoreAction(
                    this.context,
                    widget.model,
                    current,
                    action,
                  );
                  return;
                }
                if (!identical(openedRpc, widget.model.rpc) || _parkedRemoved) {
                  return;
                }
                if (action == 'open') {
                  await _resume();
                  return;
                }
                // 弹窗期间休眠状态发生跳变时拒绝执行原菜单的取消固定，防止误删或误改已唤醒会话。
                if (action == 'unpin' && opened.parked != current.parked) {
                  return;
                }
                if (await handleSessionMoreAction(
                      this.context,
                      widget.model,
                      current,
                      action,
                    ) &&
                    mounted) {
                  nav.pop();
                }
              },
            )
          else if (s.id.isNotEmpty)
            IconButton(
              tooltip: context.l10n.commonMore,
              icon: const ReiconView(Reicons.more),
              onPressed: () => unawaited(showHistoryMore(context, s)),
            ),
        ],
        bottom: PreferredSize(
          preferredSize: const Size.fromHeight(1),
          child: Divider(height: 1, color: c.line),
        ),
      ),
      body: SideSafe(
        child: Column(
          children: [
            if (_error != null) NoticeBar(_error!),
            Expanded(
              child: _loading && entries.isEmpty
                  ? const Center(child: PosseLoader())
                  : entries.isEmpty && widget.parkedTab != null
                  ? Center(
                      child: Padding(
                        padding: const EdgeInsets.all(24),
                        child: Text(
                          context.l10n.sessionDetailParked,
                          textAlign: TextAlign.center,
                          style: TextStyle(
                            fontSize: Fs.body,
                            color: c.muted,
                          ),
                        ),
                      ),
                    )
                  : Builder(
                      // 取 SideSafe 之后的 context，避免把已消费的 top/left/right 安全区重新注回滚动条
                      builder: (innerContext) => MediaQuery.removePadding(
                        context: innerContext,
                        removeBottom: true,
                        child: SelectionArea(
                          // 倒着排：一打开就在最新的消息，往上翻到头自动读更早的
                          child: ListView.builder(
                            controller: _scroll,
                            reverse: true,
                            padding: const EdgeInsets.fromLTRB(0, 8, 0, 24),
                            itemCount: rowKeys.length,
                            findChildIndexCallback: (key) =>
                                key is ValueKey<String>
                                ? rowIndex[key.value]
                                : null,
                            itemBuilder: (context, index) => KeyedSubtree(
                              key: ValueKey(rowKeys[index]),
                              child: _row(index, entries, s.agent),
                            ),
                          ),
                        ),
                      ),
                    ),
            ),
            SafeArea(
              top: false,
              child: Padding(
                padding: const EdgeInsets.fromLTRB(16, 8, 16, 8),
                child: SizedBox(
                  width: double.infinity,
                  child: FilledButton.icon(
                    onPressed: _resuming ||
                            widget.model.rpc == null ||
                            _parkedRemoved
                        ? null
                        : _resume,
                    icon: ReiconView(
                      widget.parkedTab != null
                          ? Reicons.terminal
                          : Reicons.laptop,
                      size: Ic.medium,
                    ),
                    label: Text(
                      widget.parkedTab != null
                          ? context.l10n.sessionOpen
                          : (_resuming
                                ? context.l10n.historyOpening
                                : context.l10n.historyContinueOnComputer),
                    ),
                  ),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  Widget _row(int index, List<TranscriptEntry> entries, String agent) {
    if (index >= entries.length) {
      return EarlierRow(
        loading: _loading,
        failed: _earlierFailed,
        onLoad: () => unawaited(_page(manual: true)),
      );
    }
    final entry = entries[entries.length - 1 - index];
    if (entry.tools) {
      return ToolRun(
        blocks: entry.blocks,
        initiallyOpen: widget.model.settings.expandTools,
      );
    }
    final message = entry.message!;
    if (message.role == 'reasoning') {
      return ThinkingRun(blocks: entry.blocks);
    }
    if (entry.blocks.any((block) => block.type == 'reasoning')) {
      final thoughts = entry.blocks
          .where((block) => block.type == 'reasoning')
          .toList();
      final rest = entry.blocks
          .where((block) => block.type != 'reasoning')
          .toList();
      return Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          ThinkingRun(blocks: thoughts),
          if (rest.isNotEmpty)
            MessageBubble(message: message, blocks: rest, agent: agent),
        ],
      );
    }
    return MessageBubble(message: message, blocks: entry.blocks, agent: agent);
  }
}

/// 连续的思考收成一行。夹在回复里的思考块留给那一行自己折。
List<TranscriptEntry> _foldThinking(List<TranscriptEntry> entries) {
  final out = <TranscriptEntry>[];
  for (final entry in entries) {
    final message = entry.message;
    if (!entry.tools &&
        message != null &&
        message.role == 'reasoning' &&
        out.isNotEmpty) {
      final prev = out.last;
      final prevMessage = prev.message;
      if (prevMessage != null && prevMessage.role == 'reasoning') {
        out[out.length - 1] = TranscriptEntry.message(prevMessage, [
          ...prev.blocks,
          ...entry.blocks,
        ]);
        continue;
      }
    }
    out.add(entry);
  }
  return out;
}

/// 历史页的 agent 筛选：一行小标签，选中的和别处的选中项一样是淡底陶土字，没选的只是灰字。
class _AgentChip extends StatelessWidget {
  const _AgentChip({
    required this.agent,
    required this.selected,
    required this.onTap,
  });

  final String agent;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Material(
      color: selected ? c.tint : Colors.transparent,
      borderRadius: BorderRadius.circular(Rd.pill),
      child: InkWell(
        borderRadius: BorderRadius.circular(Rd.pill),
        onTap: onTap,
        child: Padding(
          padding: EdgeInsets.fromLTRB(agent.isEmpty ? 10 : 6, 6, 10, 6),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (agent.isNotEmpty) ...[
                Opacity(
                  opacity: selected ? 1 : 0.6,
                  child: AgentTile(agent: agent, size: Ic.small),
                ),
                const SizedBox(width: 6),
              ],
              Text(
                agent.isEmpty ? context.l10n.commonAll : agentLabel(agent),
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                  color: selected ? c.accent : c.muted,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
