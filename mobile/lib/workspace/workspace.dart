import '../discussions/api.dart';
import '../discussions/discussions.dart';
import '../discussions/models.dart';
import '../discussions/room.dart';
import '../history/history.dart';
import '../history/models.dart';
import '../host/host_details_screen.dart';
import '../host/remote_pair.dart';
import '../host/remote_pair_sheet.dart';
import '../l10n/l10n.dart';
import '../ui/loading.dart';
import '../usage/usage.dart';

import 'dart:async';

import 'package:flutter/gestures.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../app_state.dart';
import '../chat/chat.dart';
import '../chat/media.dart';
import '../chat/tools.dart';
import '../desk/desk_page.dart';
import '../desk/plugin.dart';
import '../files/files.dart';
import '../git/branches.dart';
import '../git/git.dart';
import '../pair/scan.dart';
import '../protocol/pairing.dart';
import '../protocol/quic_socket.dart';
import '../protocol/rpc.dart';
import '../settings/settings.dart';
import '../terminal/terminal.dart';
import '../chat/latency_label.dart';
import '../ui/theme.dart';
import '../update/update.dart';
import '../ui/widgets.dart';
import '../ui/winkfold.dart';
import 'models.dart';
import 'new_session.dart';
import 'session_actions.dart';
import 'session_tree.dart';
import 'swipe_action_row.dart';
import '../ui/reicon.dart';

class PairScreen extends StatefulWidget {
  const PairScreen({
    super.key,
    required this.model,
    this.adding = false,
    this.note,
    this.manual = false,
  });

  final PosseAppModel model;

  /// 已经连着一台电脑，再加一台：有返回按钮，连上新电脑后自动关掉。
  final bool adding;

  /// 从首页直接扫码没成功时带过来：为什么没成，要不要一进来就展开手动输入。
  final String? note;
  final bool manual;

  @override
  State<PairScreen> createState() => _PairScreenState();
}

class _PairScreenState extends State<PairScreen> {
  final _code = TextEditingController();
  late String? _note = widget.note;
  late var _manual = widget.manual;
  var _closing = false;

  @override
  void initState() {
    super.initState();
    widget.model.addListener(_onModel);
  }

  void _onModel() {
    if (mounted && !_closing) setState(() {});
  }

  /// 扫码、粘贴、手动输入都走这里：连上了在底部提示连的是哪台电脑、走的哪个地址，
  /// 添加模式下回到首页（重新扫同一台电脑换地址也一样）；连不上的原因留在这一页上。
  Future<void> _connect(String code) async {
    setState(() => _note = null);
    final nav = Navigator.of(context);
    if (!await connectAndAnnounce(context, widget.model, code)) {
      // 已连着别的电脑时，model.error 会被那台电脑的定时刷新清掉，所以连不上的原因记在这一页上，
      // 留到下一次尝试。还在连说明被新的一次顶掉了，不算失败
      if (!mounted || widget.model.connecting) return;
      final error = widget.model.error;
      final l = context.l10n;
      setState(
        () =>
            _note = error == null ? l.homeCantConnect : friendlyError(error, l),
      );
      return;
    }
    if (widget.adding && mounted && !_closing) {
      _closing = true;
      nav.pop();
    }
  }

  @override
  void dispose() {
    widget.model.removeListener(_onModel);
    _code.dispose();
    super.dispose();
  }

  Future<void> _scan() async {
    final pick = await scanPairingCode(context);
    if (!mounted) return;
    switch (pick.end) {
      case ScanEnd.code:
        await _connect(pick.code!);
      case ScanEnd.manual:
        setState(() => _manual = true);
      case ScanEnd.denied || ScanEnd.failed:
        setState(() => _note = scanNote(context.l10n, pick.end));
      case ScanEnd.cancelled || ScanEnd.unsupported:
        break;
    }
  }

  /// 剪贴板里是配对码就直接连，不是就展开输入框让用户自己贴。
  Future<void> _paste() async {
    final data = await Clipboard.getData(Clipboard.kTextPlain);
    final text = data?.text?.trim() ?? '';
    if (!mounted) return;
    if (isPairingCode(text)) {
      await _connect(text);
      return;
    }
    setState(() {
      _manual = true;
      _note = text.isEmpty
          ? context.l10n.pairClipboardEmpty
          : context.l10n.pairClipboardNotCode;
    });
  }

  @override
  Widget build(BuildContext context) {
    final model = widget.model;
    final c = PosseColors.of(context);
    final l = context.l10n;
    final busy = model.connecting;
    final note =
        _note ?? (model.error == null ? null : friendlyError(model.error!, l));
    return Scaffold(
      appBar: widget.adding ? AppBar() : null,
      body: SafeArea(
        child: ListView(
          padding: EdgeInsets.fromLTRB(24, widget.adding ? 8 : 32, 24, 24),
          children: [
            Align(
              alignment: Alignment.centerLeft,
              // 和桌面端、手机桌面上的 App 图标同一张图（design/icon-art.png）
              child: ClipRRect(
                borderRadius: BorderRadius.circular(Rd.card),
                child: Image.asset('assets/icon.png', width: 64, height: 64),
              ),
            ),
            const SizedBox(height: 24),
            Text(
              widget.adding ? l.pairAddTitle : l.pairConnectTitle,
              style: TextStyle(
                fontSize: Fs.hero,
                fontWeight: Fw.bold,
                color: c.text,
              ),
            ),
            const SizedBox(height: 24),
            Section(
              inset: 52,
              margin: const EdgeInsets.only(bottom: 20),
              children: [
                RowTile(
                  chevron: false,
                  leading: ReiconView(
                    Reicons.desktop,
                    size: Ic.button,
                    color: c.accent,
                  ),
                  title: Text(l.pairStepOpenTitle),
                  subtitle: Text(l.pairStepOpenDetail),
                ),
              ],
            ),
            if (canScan) ...[
              FilledButton.icon(
                onPressed: busy ? null : _scan,
                icon: const ReiconView(Reicons.qrScan, size: Ic.medium),
                label: Text(busy ? l.pairConnecting : l.pairScanButton),
              ),
              const SizedBox(height: 10),
            ],
            TextButton.icon(
              onPressed: busy ? null : _paste,
              icon: const ReiconView(Reicons.paste, size: Ic.medium),
              label: Text(l.pairPasteCode),
            ),
            if (note != null) ...[const SizedBox(height: 12), NoticeBar(note)],
            const SizedBox(height: 8),
            Center(
              child: TextButton(
                style: TextButton.styleFrom(
                  backgroundColor: Colors.transparent,
                  foregroundColor: c.muted,
                ),
                onPressed: () => setState(() => _manual = !_manual),
                child: Text(_manual ? l.pairHideManual : l.pairManual),
              ),
            ),
            if (_manual) ...[
              TextField(
                controller: _code,
                minLines: 3,
                maxLines: 6,
                style: mono(Fs.small, color: c.text),
                decoration: const InputDecoration(
                  hintText: 'posse://pair?code=…',
                ),
              ),
              const SizedBox(height: 10),
              FilledButton(
                onPressed: busy ? null : () => _connect(_code.text),
                child: Text(busy ? l.pairConnecting : l.pairConnect),
              ),
            ],
          ],
        ),
      ),
    );
  }
}

/// 连上了在底部提示连的是哪台电脑、走的哪个地址。连不上的原因在 model.error。
Future<bool> connectAndAnnounce(
  BuildContext context,
  PosseAppModel model,
  String code,
) async {
  final messenger = ScaffoldMessenger.of(context);
  final l = context.l10n;
  if (!await model.connectCode(code)) return false;
  final label = model.labelOf(model.current, l);
  final name = label.isEmpty ? l.homeComputerFallback : label;
  final where = hostOf(l, model.connectedUrl);
  messenger.showSnackBar(
    SnackBar(
      content: Text(
        where == null ? l.pairConnected(name) : l.pairConnectedAt(name, where),
      ),
    ),
  );
  return true;
}

String? scanNote(AppLocalizations l, ScanEnd end) => switch (end) {
  ScanEnd.denied => l.pairCameraDenied,
  ScanEnd.failed => l.pairCameraFailed,
  _ => null,
};

/// 地址里给人看的部分：主机加端口，路径不写。QUIC 标出来，经中转的不写中转的地址（令牌也不露）。
String? hostOf(AppLocalizations l, String? url) {
  if (url == null) return null;
  final uri = Uri.tryParse(url);
  if (uri == null || uri.host.isEmpty) return null;
  if (isRelayQuicUrl(url)) return l.homeAddressRelay;
  if (isPunchedQuicUrl(url)) return l.homeAddressDirect;
  final host = uri.hasPort ? '${uri.host}:${uri.port}' : uri.host;
  if (isTsQuicUrl(url)) return '$host · Tailscale';
  return isQuicUrl(url) ? '$host · QUIC' : host;
}

/// 尚未在服务端创建的虚拟草稿工作区占位 ID，仅用于工作区选择器。
const virtualChatWorktreeId = '__posse_virtual_chat__';

const _draftsCollapseKey = '__posse_chat__';
const _botsCollapseKey = '__posse_bots__';

/// 工作区在列表里的名字：主工作区和项目同名时只写项目名，草稿工作区固定显示本地化的「草稿」。
String worktreeLabel(WorktreeRow row, [AppLocalizations? l]) {
  if (row.isChat && l != null) return l.homeDrafts;
  if (row.repo.isEmpty || row.name == row.repo) return row.name;
  return '${row.repo} / ${row.name}';
}

Future<WorktreeRow?> showWorkspacePicker(
  BuildContext context,
  List<WorktreeRow> worktrees, {
  String? selected,
  bool includeVirtualChat = false,
}) => showModalBottomSheet<WorktreeRow>(
  context: context,
  isScrollControlled: true,
  showDragHandle: true,
  useSafeArea: true,
  builder: (sheet) {
    final c = PosseColors.of(sheet);
    final l = sheet.l10n;
    final bottom = MediaQuery.paddingOf(sheet).bottom;
    final hasChat = worktrees.any((w) => w.isChat);
    final ordered = [
      if (includeVirtualChat && !hasChat)
        WorktreeRow(
          id: virtualChatWorktreeId,
          repo: '',
          name: l.homeDrafts,
          path: '',
          branch: '',
          live: 0,
          isMain: true,
          isChat: true,
        ),
      ...worktrees.where((w) => w.isChat),
      ...worktrees.where((w) => !w.isChat),
    ];
    return SizedBox(
      height: MediaQuery.sizeOf(sheet).height * 0.7,
      child: ListView(
        padding: EdgeInsets.only(bottom: bottom),
        children: [
          Section(
            title: l.sessionPickWorkspace,
            inset: 48,
            children: [
              for (final row in ordered)
                RowTile(
                  chevron: false,
                  leading: ReiconView(
                    row.isChat ? Reicons.edit : Reicons.folder,
                    size: Ic.button,
                    color: c.accent,
                  ),
                  title: Text(worktreeLabel(row, l)),
                  subtitle: row.isChat
                      ? null
                      : Text(
                          row.branch.isNotEmpty
                              ? row.branch
                              : tildePath(row.path),
                          style: mono(Fs.small, color: c.muted),
                        ),
                  trailing: row.id == selected
                      ? ReiconView(Reicons.check, color: c.accent)
                      : null,
                  onTap: () => Navigator.of(sheet).pop(row),
                ),
            ],
          ),
        ],
      ),
    );
  },
);

/// 打开一个会话：固定休眠项默认先开只读历史详情（底部按钮再原地恢复）；有原生存档的 agent 进对话页，其余直接进终端。
void openSession(
  BuildContext context,
  PosseAppModel model,
  SessionTab tab, {
  bool direct = false,
  bool replace = false,
}) {
  final nav = Navigator.of(context);
  if (tab.parked && !direct) {
    final row = model.worktrees
        .where((w) => w.id == tab.worktreeId)
        .firstOrNull;
    final route = MaterialPageRoute<void>(
      builder: (_) => HistorySessionScreen(
        model: model,
        parkedTab: tab,
        session: HistorySession(
          agent: tab.agent ?? '',
          id: tab.sessionId ?? '',
          title: cleanTitle(tab.title),
          cwd: row?.path ?? '',
          branch: row?.branch ?? '',
          updatedAt: null,
          messages: 0,
          path: tab.transcriptPath ?? '',
        ),
      ),
    );
    if (replace) {
      nav.pushReplacement(route);
    } else {
      nav.push(route);
    }
    return;
  }
  // 对话和终端二选一：顶栏的按钮在两者之间替换当前页，返回时回到打开会话之前的页面
  late Route<void> Function(SessionTab) chat;
  late Route<void> Function(SessionTab) terminal;
  chat = (current) => MaterialPageRoute<void>(
    builder: (_) => ChatScreen(
      model: model,
      tab: current,
      onOpenTerminal: (live) => nav.pushReplacement(terminal(live)),
    ),
  );
  terminal = (current) => MaterialPageRoute<void>(
    builder: (_) => TerminalScreen(
      model: model,
      tab: current,
      onOpenChat: (live) => nav.pushReplacement(chat(live)),
    ),
  );
  final route = !tab.eligible || model.settings.openMode == 'terminal'
      ? terminal(tab)
      : chat(tab);
  if (replace) {
    nav.pushReplacement(route);
  } else {
    nav.push(route);
  }
}

/// 会话这一刻在做什么，一行话。
String sessionDetail(AppLocalizations l, SessionTab tab) {
  if (tab.parked) return l.sessionDetailParked;
  final tool = tab.toolName;
  return switch (tab.shown) {
    AgentState.waiting =>
      tool == null ? l.sessionDetailWaiting : l.sessionDetailApprove(tool),
    AgentState.working =>
      tool == null ? l.sessionStateWorking : l.sessionDetailUsing(tool),
    AgentState.done => l.sessionDetailDone,
    AgentState.unread => l.sessionStateUnread,
    AgentState.tasks => l.sessionStateTasks,
    AgentState.background => l.sessionStateBackground,
    AgentState.starting => l.sessionStateStarting,
    AgentState.lost => l.sessionDetailLost,
    _ =>
      tab.agent == null
          ? l.sessionTerminal
          : (tab.eligible ? l.sessionStateIdle : l.sessionDetailTerminalOnly),
  };
}

/// 首页照桌面端侧栏：项目 → 工作区（只有主工作区时省掉这层）→ 运行中的 agent 会话，都直接展开。
/// 普通终端默认排在 agent 会话后面，长按可同工作区内自由混排，左滑露出操作按钮。
class WorkspaceScreen extends StatefulWidget {
  const WorkspaceScreen({super.key, required this.model});

  final PosseAppModel model;

  @override
  State<WorkspaceScreen> createState() => _WorkspaceScreenState();
}

class _WorkspaceScreenState extends State<WorkspaceScreen> {
  /// 列表内当前展开侧滑按钮的会话键，确保同一时间最多只展开一行。
  final ValueNotifier<String?> _openSwipe = ValueNotifier(null);
  final ScrollController _scroll = ScrollController();
  String? _lastActiveId;
  bool? _visible;
  bool _dirtyWhileHidden = false;

  PosseAppModel get model => widget.model;

  @override
  void initState() {
    super.initState();
    _lastActiveId = model.activeId;
    widget.model.addListener(_onModelChanged);
    if (model.rpc != null && !model.botChatsLoaded) {
      unawaited(model.refreshBotChats());
    }
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final visible = TickerMode.valuesOf(context).enabled;
    if (visible != _visible) {
      final wasHidden = _visible == false;
      _visible = visible;
      widget.model.setHomeVisible(this, visible);
      if (wasHidden && visible && _dirtyWhileHidden) {
        _dirtyWhileHidden = false;
        _syncActiveComputerChange();
        if (mounted) setState(() {});
      }
    }
  }

  void _onModelChanged() {
    if (!mounted) return;
    if (_visible == false) {
      _dirtyWhileHidden = true;
      return;
    }
    _syncActiveComputerChange();
    setState(() {});
  }

  void _syncActiveComputerChange() {
    if (_lastActiveId == model.activeId) return;
    _lastActiveId = model.activeId;
    if (_dragFoldProjects) {
      _projectDragToken++;
      _dragFoldProjects = false;
    }
    if (_openSwipe.value != null) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) _closeSwipe();
      });
    }
  }

  @override
  void didUpdateWidget(WorkspaceScreen old) {
    super.didUpdateWidget(old);
    if (!identical(old.model, widget.model)) {
      old.model.removeListener(_onModelChanged);
      old.model.setHomeVisible(this, false);
      widget.model.addListener(_onModelChanged);
      if (_visible case final visible?) {
        widget.model.setHomeVisible(this, visible);
      }
    }
    _syncActiveComputerChange();
  }

  @override
  void dispose() {
    widget.model.removeListener(_onModelChanged);
    widget.model.setHomeVisible(this, false);
    _openSwipe.dispose();
    _scroll.dispose();
    super.dispose();
  }

  void _closeSwipe() {
    if (_openSwipe.value != null) _openSwipe.value = null;
  }

  /// 长按拖排项目期间临时收起所有展开的项目卡片，落手后平滑恢复原展开态，不改持久折叠设置。
  var _dragFoldProjects = false;
  var _projectDragToken = 0;

  double? _boxTop(BuildContext ctx) {
    if (!ctx.mounted) return null;
    final box = ctx.findRenderObject();
    if (box is! RenderBox || !box.hasSize || !box.attached) return null;
    return box.localToGlobal(Offset.zero).dy;
  }

  /// 估算某项目收起后减少的可见子行数，用于同步预补偿滚动偏移防止上方大幅收起把当前项顶出视口。
  int _expandedProjectRows(
    String name,
    List<WorktreeRow> rows,
    Map<String, Set<String>> hiddenBotTasks,
  ) {
    if (model.isCollapsed(name)) return 0;
    if (rows.length == 1) {
      return _workspaceVisibleTabs(rows.single.id, hiddenBotTasks).length;
    }
    var count = 0;
    for (final row in rows) {
      count += 1;
      if (!model.isWorkspaceCollapsed(row.id)) {
        count += _workspaceVisibleTabs(row.id, hiddenBotTasks).length;
      }
    }
    return count;
  }

  int _expandedDraftRows(
    WorktreeRow? chatRow,
    bool showDrafts,
    Map<String, Set<String>> hiddenBotTasks,
  ) {
    if (!showDrafts ||
        chatRow == null ||
        model.isCollapsed(_draftsCollapseKey)) {
      return 0;
    }
    return _workspaceVisibleTabs(chatRow.id, hiddenBotTasks).length;
  }

  int _botDisplayRowCount(Map<String, List<_HomeBotTask>> botTasksByBot) {
    if (model.botChatsMode) {
      var count = 0;
      for (final item in model.botChatItems) {
        count++;
        final bot = _botMetaOf(item);
        final botId = discText(bot, 'id');
        if (botId.isNotEmpty && model.isBotTreeOpen(botId)) {
          count += botChatsOf(item).length;
          for (final g in discList(item['larkGroups'])) {
            final d = discMap(g['discussion']);
            if (d.isNotEmpty && discText(d, 'key').isNotEmpty) count++;
          }
          count += (botTasksByBot[botId] ?? const <_HomeBotTask>[]).length;
        }
      }
      return count + model.botOrphanLark.length;
    }
    return model.legacyDiscussions
        .where((x) => x['status'] != 'archived')
        .length;
  }

  int _expandedBotRows(
    bool showBots,
    Map<String, List<_HomeBotTask>> botTasksByBot,
  ) {
    if (!showBots || model.isCollapsed(_botsCollapseKey)) return 0;
    return _botDisplayRowCount(botTasksByBot);
  }

  int _prepareProjectDrag(
    BuildContext headerContext,
    int projectIndex, {
    required bool showDrafts,
    required bool showBots,
    required WorktreeRow? chatRow,
    required List<String> names,
    required Map<String, List<WorktreeRow>> projects,
    required Map<String, List<_HomeBotTask>> botTasksByBot,
    required Map<String, Set<String>> hiddenBotTasks,
    required VoidCallback onReady,
  }) {
    _closeSwipe();
    unawaited(HapticFeedback.mediumImpact());
    var totalExpanded =
        _expandedDraftRows(chatRow, showDrafts, hiddenBotTasks) +
        _expandedBotRows(showBots, botTasksByBot);
    var aboveExpanded = totalExpanded;
    for (var i = 0; i < names.length; i++) {
      final rows = projects[names[i]];
      if (rows == null) continue;
      final n = _expandedProjectRows(names[i], rows, hiddenBotTasks);
      totalExpanded += n;
      if (i < projectIndex) aboveExpanded += n;
    }
    final token = ++_projectDragToken;
    if (totalExpanded == 0) {
      onReady();
      return token;
    }
    final beforeTop = _boxTop(headerContext);
    // 每行约 60pt + 1pt 分隔线，先同步预挪滚动偏移把被拖标题行留在视口内，帧后再精修。
    const rowHeightEstimate = 61.0;
    setState(() => _dragFoldProjects = true);
    if (_scroll.hasClients && aboveExpanded > 0) {
      final pos = _scroll.position;
      final guess = (pos.pixels - aboveExpanded * rowHeightEstimate).clamp(
        pos.minScrollExtent,
        pos.maxScrollExtent,
      );
      if ((guess - pos.pixels).abs() > 0.5) {
        _scroll.jumpTo(guess);
      }
    }
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || !_dragFoldProjects || token != _projectDragToken) return;
      final afterTop = _boxTop(headerContext);
      if (beforeTop != null && afterTop != null && _scroll.hasClients) {
        final delta = afterTop - beforeTop;
        final pos = _scroll.position;
        final next = (pos.pixels + delta).clamp(
          pos.minScrollExtent,
          pos.maxScrollExtent,
        );
        if (delta.abs() > 2.0 && (next - pos.pixels).abs() > 1.0) {
          _scroll.jumpTo(next);
          WidgetsBinding.instance.addPostFrameCallback((_) {
            if (!mounted || !_dragFoldProjects || token != _projectDragToken) {
              return;
            }
            onReady();
          });
          return;
        }
      }
      onReady();
    });
    return token;
  }

  void _releaseProjectDrag(int token) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || token != _projectDragToken || !_dragFoldProjects) return;
      setState(() => _dragFoldProjects = false);
    });
  }

  /// 直接开相机，扫到就连；取消就回首页。没权限、开不了相机、选了手动输入或连不上时
  /// 才进「添加电脑」页，带上原因。没有原生扫码的平台直接进那一页。
  Future<void> _addComputer(BuildContext context) async {
    final pick = await scanPairingCode(context);
    if (!context.mounted) return;
    String? note;
    switch (pick.end) {
      case ScanEnd.cancelled:
        return;
      case ScanEnd.code:
        if (await connectAndAnnounce(context, model, pick.code!)) return;
        if (!context.mounted) return;
        note = model.error == null
            ? context.l10n.homeCantConnect
            : friendlyError(model.error!, context.l10n);
      case ScanEnd.denied || ScanEnd.failed:
        note = scanNote(context.l10n, pick.end);
      case ScanEnd.manual || ScanEnd.unsupported:
        break;
    }
    unawaited(
      Navigator.of(context).push(
        MaterialPageRoute<void>(
          builder: (_) => PairScreen(
            model: model,
            adding: true,
            note: note,
            manual: pick.end == ScanEnd.manual,
          ),
        ),
      ),
    );
  }

  void _showComputers(BuildContext context) {
    if (model.currentRemoteSupported) {
      unawaited(model.refreshRemoteHosts());
    }
    showModalBottomSheet<void>(
      context: context,
      showDragHandle: true,
      isScrollControlled: true,
      useSafeArea: true,
      constraints: BoxConstraints(
        maxHeight: MediaQuery.sizeOf(context).height * 0.85,
      ),
      builder: (_) => _ComputerSheet(
        model: model,
        onAdd: () {
          Navigator.of(context).pop();
          _addComputer(context);
        },
        onDesk: () {
          final nav = Navigator.of(context);
          nav.pop();
          unawaited(openDeskFullscreen(nav, model));
        },
        onHostDetails: () {
          Navigator.of(context).pop();
          Navigator.of(context).push(
            MaterialPageRoute<void>(
              builder: (_) => HostDetailsScreen(model: model),
            ),
          );
        },
        onConnectRemote: (host) {
          final sourceKey = model.currentPublicKey;
          Navigator.of(context).pop();
          unawaited(
            showRemotePairSheet(
              context,
              model: model,
              host: host,
              sourceHostKey: sourceKey,
            ),
          );
        },
        onRefreshRemote: (host, existing) {
          final sourceKey = model.currentPublicKey;
          Navigator.of(context).pop();
          unawaited(
            showRemotePairSheet(
              context,
              model: model,
              host: host,
              existingComputer: existing,
              sourceHostKey: sourceKey,
            ),
          );
        },
      ),
    );
  }

  void _openWorkspace(BuildContext context, WorktreeRow row) {
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => TabScreen(model: model, worktree: row),
      ),
    );
  }

  var _openingBot = false;

  Future<void> _openDiscussionRoom(
    BuildContext context,
    DiscJson disc, {
    String? expandBotId,
  }) async {
    final key = discText(disc, 'key');
    if (key.isEmpty) return;
    _closeSwipe();
    if (expandBotId != null && expandBotId.isNotEmpty) {
      model.setBotTreeOpen(expandBotId, true);
    }
    await Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => DiscussionRoom(
          api: DiscussionApi(model),
          room: key,
          self: model.botSelf,
        ),
      ),
    );
    if (mounted) unawaited(model.refreshBotChats());
  }

  Future<void> _openBotDirect(BuildContext context, DiscJson item) async {
    if (_openingBot) return;
    final bot = _botMetaOf(item);
    final id = discText(bot, 'id');
    final chats = botChatsOf(item);
    if (chats.isNotEmpty) {
      await _openDiscussionRoom(context, chats.first, expandBotId: id);
      return;
    }
    if (id.isEmpty) return;
    final startRpc = model.rpc;
    if (startRpc == null) return;
    _openingBot = true;
    final l = context.l10n;
    try {
      final res = await DiscussionApi(model)
          .callRpc('bot.chat.open', {'id': id});
      final disc = discMap(res['discussion']);
      if (!context.mounted ||
          !identical(model.rpc, startRpc) ||
          discText(disc, 'key').isEmpty) {
        return;
      }
      await _openDiscussionRoom(context, disc, expandBotId: id);
    } catch (error) {
      if (!context.mounted || !identical(model.rpc, startRpc)) return;
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(friendlyError(error, l))));
    } finally {
      _openingBot = false;
    }
  }

  Future<void> _createBotParallelChat(
    BuildContext context,
    DiscJson item,
  ) async {
    if (_openingBot) return;
    final bot = _botMetaOf(item);
    final id = discText(bot, 'id');
    if (id.isEmpty) return;
    final startRpc = model.rpc;
    if (startRpc == null) return;
    _openingBot = true;
    final l = context.l10n;
    try {
      final disc = await createBotParallelChat(context, model, bot);
      if (!context.mounted || !identical(model.rpc, startRpc) || disc == null) {
        return;
      }
      await _openDiscussionRoom(context, disc, expandBotId: id);
    } catch (error) {
      if (!context.mounted || !identical(model.rpc, startRpc)) return;
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(friendlyError(error, l))));
    } finally {
      _openingBot = false;
    }
  }

  Future<void> _showBotActionsSheet(BuildContext context, DiscJson item) async {
    final bot = _botMetaOf(item);
    final botId = discText(bot, 'id');
    if (botId.isEmpty) return;
    final botName = discText(bot, 'name');
    final action = await showModalBottomSheet<String>(
      context: context,
      backgroundColor: PosseColors.of(context).canvas,
      showDragHandle: true,
      builder: (sheet) {
        final c = PosseColors.of(sheet);
        final l = sheet.l10n;
        return SafeArea(
          top: false,
          child: Padding(
            padding: const EdgeInsets.fromLTRB(12, 0, 12, 12),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Padding(
                  padding: const EdgeInsets.fromLTRB(6, 0, 6, 10),
                  child: Row(
                    children: [
                      Flexible(
                        child: Text(
                          botName,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: Fs.title,
                            fontWeight: Fw.bold,
                            color: c.text,
                          ),
                        ),
                      ),
                      if (discText(bot, 'permission').isNotEmpty) ...[
                        const SizedBox(width: 8),
                        BotPolicyBadge(
                          permission: discText(bot, 'permission'),
                          sandbox: discText(bot, 'sandbox'),
                        ),
                      ],
                    ],
                  ),
                ),
                Section(
                  margin: EdgeInsets.zero,
                  children: [
                    RowTile(
                      compact: true,
                      chevron: false,
                      leading: ReiconView(
                        Reicons.add,
                        size: Ic.medium,
                        color: c.accent,
                      ),
                      title: Text(l.botsNewParallelChat),
                      onTap: () => Navigator.of(sheet).pop('new'),
                    ),
                    RowTile(
                      compact: true,
                      chevron: false,
                      leading: ReiconView(
                        Reicons.chat,
                        size: Ic.medium,
                        color: c.accent,
                      ),
                      title: Text(l.botsMainChat),
                      onTap: () => Navigator.of(sheet).pop('open'),
                    ),
                  ],
                ),
              ],
            ),
          ),
        );
      },
    );
    if (!context.mounted) return;
    if (action == 'new') {
      await _createBotParallelChat(context, item);
    } else if (action == 'open') {
      await _openBotDirect(context, item);
    }
  }

  Future<void> _openDraftsDetail(BuildContext context) async {
    final startRpc = model.rpc;
    if (startRpc == null || model.isOpeningDraftsFor(startRpc)) return;
    final l = context.l10n;
    model.setOpeningDrafts(startRpc);
    try {
      final row = await model.ensureChatWorktree(
        l.homeDrafts,
        expectedRpc: startRpc,
      );
      if (!context.mounted ||
          !(ModalRoute.of(context)?.isCurrent ?? true) ||
          row == null ||
          !identical(model.rpc, startRpc)) {
        return;
      }
      _openWorkspace(context, row);
    } catch (error) {
      if (!context.mounted || !identical(model.rpc, startRpc)) return;
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(friendlyError(error, l))));
    } finally {
      if (model.isOpeningDraftsFor(startRpc)) {
        model.setOpeningDrafts(null);
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final projects = <String, List<WorktreeRow>>{};
    for (final row in model.worktrees) {
      projects
          .putIfAbsent(row.repo.isEmpty ? row.name : row.repo, () => [])
          .add(row);
    }
    final hasAnyChat = model.worktrees.any((w) => w.isChat);
    WorktreeRow? chatRow;
    for (final entry in projects.entries.toList()) {
      if (entry.value.length == 1 && entry.value.single.isChat) {
        chatRow = entry.value.single;
        projects.remove(entry.key);
        break;
      }
    }
    // 草稿项目另加了其他工作区时已在下方项目列表完整显示，顶部不再重复画空草稿卡片。
    final showDrafts =
        chatRow != null ||
        (!hasAnyChat &&
            model.rpc != null &&
            !model.connecting &&
            model.error == null &&
            model.supportsChat);
    final showBots = model.hasHomeBots;
    final botTasksByBot = _botTasksByBot();
    final hiddenBotTasks = _hiddenBotTaskIdsByWorktree(botTasksByBot);
    final names = model.orderProjects(projects.keys.toList());
    final orderedWorktrees = <WorktreeRow>[
      ?chatRow,
      for (final name in names) ...projects[name]!,
    ];
    final byStatus = model.settings.homeByStatus;
    final orderedTabs = <String, List<SessionTab>>{
      for (final row in orderedWorktrees)
        row.id: model.orderSessions(
          row.id,
          byStatus
              ? (model.tabs[row.id] ?? const <SessionTab>[])
              : _workspaceVisibleTabs(row.id, hiddenBotTasks),
        ),
    };
    final treeIndex = HomeSessionIndex(
      worktrees: orderedWorktrees,
      orderedTabs: orderedTabs,
      draftsLabel: l.homeDrafts,
      mainLabel: l.workspaceMain,
    );
    var waiting = 0;
    for (final list in model.tabs.values) {
      waiting += list.where((t) => _stateOf(t) == AgentState.waiting).length;
    }
    return Scaffold(
      appBar: AppBar(
        toolbarHeight: 60,
        // 胶囊左边和下面的用量条、项目卡片对齐
        titleSpacing: 10,
        title: Row(
          children: [
            // 胶囊用掉按钮以外的全部宽度、靠左，电脑名写得下就写全
            Expanded(
              child: Align(
                alignment: Alignment.centerLeft,
                child: Material(
                  color: c.fill,
                  borderRadius: BorderRadius.circular(Rd.pill),
                  child: InkWell(
                    borderRadius: BorderRadius.circular(Rd.pill),
                    onTap: () => _showComputers(context),
                    child: Padding(
                      padding: const EdgeInsets.fromLTRB(10, 6, 6, 6),
                      child: _ConnectionLine(model: model),
                    ),
                  ),
                ),
              ),
            ),
          ],
        ),
        actions: [
          // 刷新靠下拉；切换、忘掉、扫码添加电脑都在标题旁的电脑胶囊里，加电脑不常用，不占顶栏
          // 断线时历史和新建都点不了，收起来把位置让给电脑胶囊写全连接状态
          AnimatedSize(
            duration: const Duration(milliseconds: 260),
            curve: Curves.easeOutCubic,
            child: model.rpc == null
                ? const SizedBox.shrink()
                : Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      // 延迟排在按钮这一组最前面，左右各空 8，和图标按钮之间看着一样宽；
                      // 点击可原位切换显示「直连/中转」，槽位宽锁定不抖动；断线重连时不显示
                      if (!model.connecting)
                        Padding(
                          padding: const EdgeInsets.symmetric(horizontal: 8),
                          child: ValueListenableBuilder<int>(
                            valueListenable: model.latencyNotifier,
                            builder: (context, _, _) => LatencyLabel(
                              latency: model.latency,
                              unresponsive: model.unresponsive,
                              route: shortRouteLabel(
                                l,
                                model.connectedUrl,
                                peerRoute: model.tailscalePeerRoute,
                              ),
                              alignment: AlignmentDirectional.centerEnd,
                              gap: 0,
                              size: Ic.small,
                            ),
                          ),
                        ),
                      IconButton(
                        tooltip: l.homeHistoryTip,
                        visualDensity: VisualDensity.compact,
                        onPressed: () => Navigator.of(context).push(
                          MaterialPageRoute<void>(
                            builder: (_) => HistoryScreen(model: model),
                          ),
                        ),
                        icon: const ReiconView(Reicons.clock),
                      ),
                      IconButton(
                        tooltip: l.sessionNew,
                        visualDensity: VisualDensity.compact,
                        onPressed: () => showNewSession(context, model),
                        icon: ReiconView(
                          Reicons.addCircle,
                          size: Ic.button,
                          color: c.text,
                        ),
                      ),
                    ],
                  ),
          ),
          IconButton(
            tooltip: l.homeSettingsTip,
            visualDensity: VisualDensity.compact,
            onPressed: () => Navigator.of(context).push(
              MaterialPageRoute<void>(
                builder: (_) => SettingsScreen(
                  model: model,
                  onComputers: () => _showComputers(context),
                ),
              ),
            ),
            icon: ReiconView(Reicons.settings, size: Ic.button, color: c.text),
          ),
          const SizedBox(width: 10),
        ],
      ),
      body: SideSafe(
        child: model.worktrees.isEmpty && !showDrafts && !showBots
            // 断线重连时还不知道电脑上有没有工作区，不说「还没有工作区」
            ? (model.connecting || (model.rpc == null && model.link != null)
                  ? const Center(child: PosseLoader())
                  : model.disconnected
                  ? _DisconnectedList(
                      model: model,
                      onAdd: () => _addComputer(context),
                    )
                  : EmptyState(
                      icon: model.error == null
                          ? Reicons.folderOpen
                          : Reicons.cloudOff,
                      text: model.error == null
                          ? l.homeNoWorkspaces
                          : friendlyError(model.error!, l),
                      error: model.error != null,
                      action: TextButton(
                        onPressed: model.retry,
                        child: Text(l.commonRetry),
                      ),
                    ))
            // 长按项目标题行拖动排序项目，长按会话行同工作区内拖动排序会话，顺序按电脑分别存在手机上。
            // 报错浮在列表上面、断线写在电脑胶囊里，都不插进列表，免得列表跟着跳
            : Stack(
                children: [
                  NotificationListener<ScrollStartNotification>(
                    onNotification: (notification) {
                      if (notification.depth == 0) _closeSwipe();
                      return false;
                    },
                    child: CustomScrollView(
                      controller: _scroll,
                      physics: const BouncingScrollPhysics(
                        parent: AlwaysScrollableScrollPhysics(),
                      ),
                      slivers: [
                        SliverToBoxAdapter(
                          child: Padding(
                            padding: const EdgeInsets.only(top: 8),
                            child: Column(
                              children: [
                                UpdateBanner(model: model),
                                if (waiting > 0) _WaitingBanner(count: waiting),
                                UsageCard(model: model),
                                Padding(
                                  // 和项目卡片同宽
                                  padding: const EdgeInsets.fromLTRB(
                                    10,
                                    0,
                                    10,
                                    10,
                                  ),
                                  child: Segmented(
                                    labels: [
                                      l.homeTabProjects,
                                      l.homeTabRunning,
                                    ],
                                    selected: byStatus ? 1 : 0,
                                    onChanged: (i) {
                                      _closeSwipe();
                                      // 每次切进来按当下的状态重排一次
                                      model.runOrder = null;
                                      model.updateSettings(
                                        (s) => s.homeByStatus = i == 1,
                                      );
                                    },
                                  ),
                                ),
                              ],
                            ),
                          ),
                        ),
                        if (byStatus)
                          SliverToBoxAdapter(
                            child: _running(context, treeIndex),
                          )
                        else ...[
                          if (showDrafts)
                            SliverToBoxAdapter(
                              child: Section(
                                inset: _dividerInset,
                                margin: const EdgeInsets.fromLTRB(
                                  10,
                                  0,
                                  10,
                                  10,
                                ),
                                folded:
                                    _dragFoldProjects ||
                                    model.isCollapsed(_draftsCollapseKey),
                                foldInstant: _dragFoldProjects,
                                children: _draftsSection(
                                  context,
                                  chatRow,
                                  treeIndex,
                                  hiddenBotTasks: hiddenBotTasks,
                                ),
                              ),
                            ),
                          if (showBots)
                            SliverToBoxAdapter(
                              child: Section(
                                key: const ValueKey('home-bots-section'),
                                inset: _dividerInset,
                                margin: const EdgeInsets.fromLTRB(
                                  10,
                                  0,
                                  10,
                                  10,
                                ),
                                folded:
                                    _dragFoldProjects ||
                                    model.isCollapsed(_botsCollapseKey),
                                foldInstant: _dragFoldProjects,
                                children: _botsSection(
                                  context,
                                  botTasksByBot: botTasksByBot,
                                ),
                              ),
                            ),
                          SliverReorderableList(
                            itemCount: names.length,
                            onReorderStart: (_) => _closeSwipe(),
                            proxyDecorator: (child, _, animation) {
                              final token = _projectDragToken;
                              return _DragProxyObserver(
                                onDispose: () => _releaseProjectDrag(token),
                                child: SectionDragLift(
                                  animation: animation,
                                  child: child,
                                ),
                              );
                            },
                            onReorderItem: (from, to) {
                              final order = List.of(names);
                              order.insert(to, order.removeAt(from));
                              model.setProjectOrder(order);
                            },
                            itemBuilder: (context, i) => Section(
                              key: ValueKey(names[i]),
                              inset: _dividerInset,
                              // 左右和卡片之间一样宽
                              margin: const EdgeInsets.fromLTRB(10, 0, 10, 10),
                              folded:
                                  _dragFoldProjects ||
                                  model.isCollapsed(names[i]),
                              foldInstant: _dragFoldProjects,
                              children: _project(
                                context,
                                names[i],
                                projects[names[i]]!,
                                i,
                                treeIndex: treeIndex,
                                showDrafts: showDrafts,
                                showBots: showBots,
                                chatRow: chatRow,
                                names: names,
                                projects: projects,
                                botTasksByBot: botTasksByBot,
                                hiddenBotTasks: hiddenBotTasks,
                              ),
                            ),
                          ),
                        ],
                        const SliverToBoxAdapter(child: SizedBox(height: 32)),
                      ],
                    ),
                  ),
                  Positioned(
                    top: 8,
                    left: 16,
                    right: 16,
                    child: _FloatingError(model: model),
                  ),
                ],
              ),
      ),
    );
  }

  /// 项目行 / 工作区行右侧的圆形加号：快捷弹出已锁定对应工作区的新建会话面板；断线时隐藏。
  Widget? _newSessionButton(
    BuildContext context, {
    required Key key,
    required String tooltip,
    required VoidCallback onTap,
  }) {
    if (model.rpc == null) return null;
    final c = PosseColors.of(context);
    return Tooltip(
      message: tooltip,
      child: Material(
        color: c.fill,
        shape: const CircleBorder(),
        child: InkWell(
          key: key,
          customBorder: const CircleBorder(),
          onTap: () {
            _closeSwipe();
            onTap();
          },
          child: SizedBox.square(
            dimension: 32,
            child: ReiconView(Reicons.add, size: Ic.medium, color: c.muted),
          ),
        ),
      ),
    );
  }

  List<Widget> _draftsSection(
    BuildContext context,
    WorktreeRow? row,
    HomeSessionIndex treeIndex, {
    Map<String, Set<String>> hiddenBotTasks = const {},
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final collapsed =
        _dragFoldProjects || model.isCollapsed(_draftsCollapseKey);
    final sessionList = row == null
        ? null
        : _sessionsWidget(context, row, treeIndex);
    final addAction = _newSessionButton(
      context,
      key: const ValueKey('new-session-drafts'),
      tooltip: l.homeNewDraft,
      onTap: () => showNewSession(context, model, forChat: true),
    );
    return [
      _ProjectHeader(
        name: l.homeDrafts,
        icon: _projectIcon(c, row, fallback: Reicons.edit),
        count: row == null
            ? 0
            : _workspaceVisibleLiveCount(row, hiddenBotTasks),
        expandable: sessionList != null,
        collapsed: collapsed,
        state: row == null
            ? AgentState.none
            : _projectState([row], hiddenBotTasks: hiddenBotTasks),
        extraAction: addAction,
        onToggle: () {
          _closeSwipe();
          model.toggleProject(_draftsCollapseKey);
        },
        onOpen: () {
          _closeSwipe();
          if (row != null) {
            _openWorkspace(context, row);
          } else {
            unawaited(_openDraftsDetail(context));
          }
        },
      ),
      ?sessionList,
    ];
  }

  DiscJson _botMetaOf(DiscJson item) => discMap(item['bot']);

  int _discUnreadCount(DiscJson disc) {
    final key = discText(disc, 'key');
    if (key.isEmpty) return 0;
    final read = model.botChatReads[key] ?? 0;
    final seq = discInt(disc, 'msgSeq');
    return seq > read ? seq - read : 0;
  }

  bool _discUnread(DiscJson disc) => _discUnreadCount(disc) > 0;

  bool _isAggregatedBotTaskTab(SessionTab tab, Set<String> liveBotIds) {
    if (tab.pinned || tab.parked || tab.posse == 'lost') return false;
    final botId = tab.botId;
    final taskId = tab.taskId;
    if (botId == null || botId.isEmpty || taskId == null || taskId.isEmpty) {
      return false;
    }
    return liveBotIds.contains(botId);
  }

  /// 按桌面端优先级（手动改名 > 任务标题 > 清洗后的终端标题）解析机器人任务子行标题与定时任务标识。
  ({String displayTitle, bool isSchedule}) _resolveBotTaskDisplay({
    String? customName,
    String? taskTitle,
    required String rawTitle,
    String? scheduleId,
  }) {
    final custom = customName?.trim() ?? '';
    final task = taskTitle?.trim() ?? '';
    final cleanedRaw = cleanTitle(rawTitle).trim();
    final base = custom.isNotEmpty
        ? custom
        : task.isNotEmpty
        ? task
        : (cleanedRaw.isNotEmpty ? cleanedRaw : rawTitle.trim());
    final cleanedBase = cleanTitle(base).trim();
    final effective = cleanedBase.isNotEmpty ? cleanedBase : base;
    final cleanedTask = task.isNotEmpty ? cleanTitle(task).trim() : null;
    final isSched = isScheduleBotTask(
      scheduleId: scheduleId,
      taskTitle: cleanedTask,
      title: effective,
    );
    return (
      displayTitle: isSched ? stripScheduleTitlePrefix(effective) : effective,
      isSchedule: isSched,
    );
  }

  /// 按机器人 ID 汇总应展示在「机器人」卡片子树中的运行中任务终端：
  /// 以 bot.chat.list 的 tasks 为基础，叠加 model.tabs 的实时状态与增量终端，按创建时间倒序排。
  Map<String, List<_HomeBotTask>> _botTasksByBot() {
    if (!model.botChatsMode || model.botChatItems.isEmpty) return const {};
    final liveBotIds = <String>{};
    for (final item in model.botChatItems) {
      final id = discText(_botMetaOf(item), 'id');
      if (id.isNotEmpty) liveBotIds.add(id);
    }
    if (liveBotIds.isEmpty) return const {};

    final worktreeById = <String, WorktreeRow>{
      for (final w in model.worktrees) w.id: w,
    };
    final worktreesFresher =
        !model.tabsStale &&
        model.lastWorktreesRefreshedAt != null &&
        (model.lastBotChatsRefreshedAt == null ||
            !model.lastWorktreesRefreshedAt!.isBefore(
              model.lastBotChatsRefreshedAt!,
            ));

    final liveTabByTerminal = <String, SessionTab>{};
    for (final list in model.tabs.values) {
      for (final tab in list) {
        liveTabByTerminal[tab.terminalId] = tab;
      }
    }

    final byBot = <String, List<_HomeBotTask>>{};
    final seenByBot = <String, Set<String>>{};

    void addTask(String botId, _HomeBotTask task) {
      final seen = seenByBot.putIfAbsent(botId, () => <String>{});
      if (!seen.add(task.tab.terminalId)) return;
      (byBot[botId] ??= []).add(task);
    }

    for (final item in model.botChatItems) {
      final botId = discText(_botMetaOf(item), 'id');
      if (botId.isEmpty) continue;
      for (final raw in botTasksOf(item)) {
        final termId = discText(raw, 'terminalId');
        if (termId.isEmpty) continue;
        final liveTab = liveTabByTerminal[termId];
        // 若实时列表里该终端已被手动固定或进入休眠/丢失，不再聚合在机器人名下
        if (liveTab != null &&
            (liveTab.pinned || liveTab.parked || liveTab.posse == 'lost')) {
          continue;
        }
        final worktreeId = discText(raw, 'worktreeId').isNotEmpty
            ? discText(raw, 'worktreeId')
            : (liveTab?.worktreeId ?? discText(raw, 'workspaceId'));
        // 当工作区/tabs 快照比 bot.chat.list 更新且已确认该工作区不存在此终端时，跳过旧快照幽灵行
        if (liveTab == null && worktreesFresher && worktreeId.isNotEmpty) {
          final wtRow = worktreeById[worktreeId];
          if (wtRow != null &&
              (wtRow.terminals == 0 || model.tabs.containsKey(worktreeId))) {
            continue;
          }
        }
        final schedId =
            liveTab?.scheduleId ??
            (discText(raw, 'scheduleId').isNotEmpty
                ? discText(raw, 'scheduleId')
                : null);
        final taskTitle =
            liveTab?.taskTitle ??
            (discText(raw, 'taskTitle').isNotEmpty
                ? discText(raw, 'taskTitle')
                : null);
        final customName =
            liveTab?.customName ??
            (discText(raw, 'customName').isNotEmpty
                ? discText(raw, 'customName')
                : null);
        final createdAt = (liveTab != null && liveTab.createdAt > 0
            ? DateTime.fromMillisecondsSinceEpoch(liveTab.createdAt)
            : DateTime.tryParse(discText(raw, 'createdAt'))?.toLocal());
        final rawTitle = liveTab?.title ?? discText(raw, 'title');
        final tab =
            liveTab ??
            SessionTab(
              worktreeId: worktreeId,
              title: rawTitle.isNotEmpty
                  ? rawTitle
                  : (discText(raw, 'agent').isNotEmpty
                        ? discText(raw, 'agent')
                        : 'shell'),
              terminalId: termId,
              customName: customName,
              agent: discText(raw, 'agent').isNotEmpty
                  ? discText(raw, 'agent')
                  : null,
              state: discText(raw, 'state').isNotEmpty
                  ? discText(raw, 'state')
                  : null,
              sessionId: discText(raw, 'sessionId').isNotEmpty
                  ? discText(raw, 'sessionId')
                  : null,
              taskId: discText(raw, 'taskId').isNotEmpty
                  ? discText(raw, 'taskId')
                  : null,
              taskTitle: taskTitle,
              botId: botId,
              scheduleId: schedId,
              createdAt: createdAt?.millisecondsSinceEpoch ?? 0,
              transcriptPath: discText(raw, 'transcriptPath').isNotEmpty
                  ? discText(raw, 'transcriptPath')
                  : null,
              toolName: discText(raw, 'toolName').isNotEmpty
                  ? discText(raw, 'toolName')
                  : null,
              prompt: discText(raw, 'prompt').isNotEmpty
                  ? discText(raw, 'prompt')
                  : null,
              posse: discText(raw, 'posseStatus').isNotEmpty
                  ? discText(raw, 'posseStatus')
                  : null,
            );
        final resolved = _resolveBotTaskDisplay(
          customName: customName,
          taskTitle: taskTitle,
          rawTitle: rawTitle.isNotEmpty ? rawTitle : tab.title,
          scheduleId: schedId,
        );
        addTask(
          botId,
          _HomeBotTask(
            tab: tab,
            displayTitle: resolved.displayTitle,
            isSchedule: resolved.isSchedule,
            createdAt: createdAt,
          ),
        );
      }
    }

    // 补充实时订阅里刚创建但 bot.chat.list 尚未轮询到的任务终端
    for (final list in model.tabs.values) {
      for (final tab in list) {
        if (!_isAggregatedBotTaskTab(tab, liveBotIds)) continue;
        final botId = tab.botId!;
        final resolved = _resolveBotTaskDisplay(
          customName: tab.customName,
          taskTitle: tab.taskTitle,
          rawTitle: tab.title,
          scheduleId: tab.scheduleId,
        );
        final createdAt = tab.createdAt > 0
            ? DateTime.fromMillisecondsSinceEpoch(tab.createdAt)
            : null;
        addTask(
          botId,
          _HomeBotTask(
            tab: tab,
            displayTitle: resolved.displayTitle,
            isSchedule: resolved.isSchedule,
            createdAt: createdAt,
          ),
        );
      }
    }

    for (final list in byBot.values) {
      list.sort((a, b) {
        final ta = a.createdAt;
        final tb = b.createdAt;
        if (ta != null && tb != null && !ta.isAtSameMomentAs(tb)) {
          return tb.compareTo(ta);
        }
        if ((ta != null) != (tb != null)) return ta != null ? -1 : 1;
        return a.tab.terminalId.compareTo(b.tab.terminalId);
      });
    }
    return byBot;
  }

  Map<String, Set<String>> _hiddenBotTaskIdsByWorktree(
    Map<String, List<_HomeBotTask>> botTasksByBot,
  ) {
    if (botTasksByBot.isEmpty) return const {};
    final out = <String, Set<String>>{};
    for (final list in botTasksByBot.values) {
      for (final task in list) {
        final wt = task.tab.worktreeId;
        if (wt.isEmpty) continue;
        (out[wt] ??= <String>{}).add(task.tab.terminalId);
      }
    }
    return out;
  }

  List<SessionTab> _workspaceVisibleTabs(
    String worktreeId,
    Map<String, Set<String>> hiddenBotTasks,
  ) {
    final tabs = model.tabs[worktreeId] ?? const <SessionTab>[];
    final hidden = hiddenBotTasks[worktreeId];
    if (hidden == null || hidden.isEmpty || tabs.isEmpty) return tabs;
    return [
      for (final t in tabs)
        if (!hidden.contains(t.terminalId)) t,
    ];
  }

  int _workspaceVisibleLiveCount(
    WorktreeRow row,
    Map<String, Set<String>> hiddenBotTasks,
  ) {
    final hidden = hiddenBotTasks[row.id];
    if (hidden == null || hidden.isEmpty) return row.live;
    final liveTabs = model.tabs[row.id];
    if (liveTabs != null) {
      var deducted = 0;
      for (final t in liveTabs) {
        if (!t.parked && t.posse != 'lost' && hidden.contains(t.terminalId)) {
          deducted++;
        }
      }
      final rem = row.live - deducted;
      return rem > 0 ? rem : 0;
    }
    final rem = row.live - hidden.length;
    return rem > 0 ? rem : 0;
  }

  ({int unread, bool waiting, bool working, bool taskUnread, bool hasChildren})
  _botItemStats(
    DiscJson item, {
    required List<DiscJson> chats,
    required List<DiscJson> groups,
    required List<_HomeBotTask> tasks,
  }) {
    var unread = 0;
    var waiting = false;
    var working = false;
    var taskUnread = false;
    void accumDisc(DiscJson d) {
      if (discInt(d, 'questions') +
              discInt(d, 'requests') +
              discInt(d, 'pendingPerms') +
              discInt(d, 'liveWaiting') >
          0) {
        waiting = true;
      }
      if (discInt(d, 'active') > 0) working = true;
      unread += _discUnreadCount(d);
    }

    for (final ch in chats) {
      accumDisc(ch);
    }
    for (final g in groups) {
      accumDisc(discMap(g['discussion']));
    }
    for (final bt in tasks) {
      switch (_stateOf(bt.tab)) {
        case AgentState.waiting:
          waiting = true;
        case AgentState.unread:
          unread += 1;
          taskUnread = true;
        case AgentState.working:
        case AgentState.tasks:
        case AgentState.starting:
          working = true;
        default:
          break;
      }
    }
    return (
      unread: unread,
      waiting: waiting,
      working: working,
      taskUnread: taskUnread,
      hasChildren: chats.isNotEmpty || groups.isNotEmpty || tasks.isNotEmpty,
    );
  }

  AgentState _botsState(Map<String, List<_HomeBotTask>> botTasksByBot) {
    var hasWorking = false;
    var hasUnread = false;
    // botChatsMode 下讨论/飞书未读仅用灰色数字展示、不画铃铛，故不向头部冒泡 AgentState.unread，
    // 避免收起时亮铃铛、点开后找不到铃铛；仅任务终端（子行会画铃铛）与旧版讨论降级分支冒泡未读铃铛。
    bool checkDisc(DiscJson disc, {required bool trackUnread}) {
      if (disc.isEmpty || discText(disc, 'key').isEmpty) return false;
      if (discInt(disc, 'questions') +
              discInt(disc, 'requests') +
              discInt(disc, 'pendingPerms') +
              discInt(disc, 'liveWaiting') >
          0) {
        return true;
      }
      if (discInt(disc, 'active') > 0) hasWorking = true;
      if (trackUnread && _discUnread(disc)) hasUnread = true;
      return false;
    }

    if (model.botChatsMode) {
      for (final item in model.botChatItems) {
        final botId = discText(_botMetaOf(item), 'id');
        for (final ch in botChatsOf(item)) {
          if (checkDisc(ch, trackUnread: false)) return AgentState.waiting;
        }
        for (final g in discList(item['larkGroups'])) {
          if (checkDisc(discMap(g['discussion']), trackUnread: false)) {
            return AgentState.waiting;
          }
        }
        for (final bt in botTasksByBot[botId] ?? const <_HomeBotTask>[]) {
          switch (_stateOf(bt.tab)) {
            case AgentState.waiting:
              return AgentState.waiting;
            case AgentState.working:
            case AgentState.tasks:
            case AgentState.starting:
              hasWorking = true;
            case AgentState.unread:
              hasUnread = true;
            default:
              break;
          }
        }
      }
      for (final o in model.botOrphanLark) {
        if (checkDisc(o, trackUnread: false)) return AgentState.waiting;
      }
    } else {
      for (final item in model.legacyDiscussions) {
        if (item['status'] == 'archived') continue;
        if (checkDisc(item, trackUnread: true)) return AgentState.waiting;
      }
    }
    if (hasWorking) return AgentState.working;
    return hasUnread ? AgentState.unread : AgentState.none;
  }

  List<Widget> _botsSection(
    BuildContext context, {
    required Map<String, List<_HomeBotTask>> botTasksByBot,
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final collapsed = _dragFoldProjects || model.isCollapsed(_botsCollapseKey);
    if (model.botChatsMode) {
      final count = model.botChatItems.length + model.botOrphanLark.length;
      final hasItems = count > 0;
      return [
        _ProjectHeader(
          name: l.discTitle,
          icon: _projectIcon(c, null, fallback: Reicons.bot),
          count: count,
          expandable: hasItems,
          collapsed: collapsed,
          state: _botsState(botTasksByBot),
          onToggle: () {
            _closeSwipe();
            model.toggleProject(_botsCollapseKey);
          },
        ),
        if (hasItems) _botsTreeBody(context, botTasksByBot: botTasksByBot),
      ];
    }
    final active = model.legacyDiscussions
        .where((x) => x['status'] != 'archived')
        .toList();
    return [
      _ProjectHeader(
        name: l.discTitle,
        icon: _projectIcon(c, null, fallback: Reicons.bot),
        count: active.length,
        expandable: active.isNotEmpty,
        collapsed: collapsed,
        state: _botsState(botTasksByBot),
        onToggle: () {
          _closeSwipe();
          model.toggleProject(_botsCollapseKey);
        },
      ),
      for (final item in active) _homeLegacyDiscRow(context, item),
    ];
  }

  /// 对齐桌面端平铺三列网格：所有机器人直接平铺为可独立折叠子树，不再切「其他机器人」双列抽屉；
  /// 展开后用左侧竖向 hairline 引导线列出并行 1:1 会话、归属飞书群与运行中任务终端。
  Widget _botsTreeBody(
    BuildContext context, {
    required Map<String, List<_HomeBotTask>> botTasksByBot,
  }) {
    final c = PosseColors.of(context);
    final now = DateTime.now();
    final hasBots = model.botChatItems.isNotEmpty;
    final hasOrphans = model.botOrphanLark.isNotEmpty;
    return Padding(
      padding: const EdgeInsets.fromLTRB(6, 4, 6, 8),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          for (final item in model.botChatItems)
            _homeBotNode(
              context,
              item,
              tasks:
                  botTasksByBot[discText(_botMetaOf(item), 'id')] ??
                  const <_HomeBotTask>[],
              now: now,
            ),
          if (hasBots && hasOrphans)
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
              child: Divider(height: 1, thickness: 1, color: c.line),
            ),
          for (final o in model.botOrphanLark)
            _homeOrphanLarkRow(context, o, now: now),
        ],
      ),
    );
  }

  Widget _homeBotNode(
    BuildContext context,
    DiscJson item, {
    required List<_HomeBotTask> tasks,
    required DateTime now,
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final bot = _botMetaOf(item);
    final botId = discText(bot, 'id');
    final botName = discText(bot, 'name');
    final chats = botChatsOf(item);
    final groups = <DiscJson>[
      for (final g in discList(item['larkGroups']))
        if (discText(discMap(g['discussion']), 'key').isNotEmpty) g,
    ];
    final st = _botItemStats(item, chats: chats, groups: groups, tasks: tasks);
    final hasChildren = st.hasChildren;
    final isOpen =
        hasChildren && botId.isNotEmpty && model.isBotTreeOpen(botId);
    final hasLark =
        discText(item, 'larkDmAppId').isNotEmpty ||
        discText(item, 'larkDmAppName').isNotEmpty ||
        groups.isNotEmpty;
    final primaryKey = botPrimaryChatKey(chats, botName);
    final showFoldedSignals = !isOpen && hasChildren;

    final head = Material(
      color: Colors.transparent,
      borderRadius: BorderRadius.circular(Rd.button),
      child: InkWell(
        key: ValueKey('home-bot-row-$botId'),
        borderRadius: BorderRadius.circular(Rd.button),
        onTap: () {
          _closeSwipe();
          if (hasChildren && botId.isNotEmpty) {
            model.toggleBotTree(botId);
          } else {
            unawaited(_openBotDirect(context, item));
          }
        },
        onLongPress: botId.isEmpty
            ? null
            : () {
                _closeSwipe();
                unawaited(_showBotActionsSheet(context, item));
              },
        child: ConstrainedBox(
          constraints: const BoxConstraints(minHeight: 40),
          child: Padding(
            padding: const EdgeInsets.fromLTRB(8, 6, 6, 6),
            child: Row(
              children: [
                // 固定宽度折叠槽，保证有无子会话的机器人头像严格垂直对齐
                SizedBox(
                  width: Ic.small,
                  height: Ic.small,
                  child: hasChildren
                      ? Center(
                          child: AnimatedRotation(
                            turns: isOpen ? 0.25 : 0.0,
                            duration: const Duration(milliseconds: 160),
                            curve: Curves.easeOutCubic,
                            child: ReiconView(
                              Reicons.chevronRight,
                              size: Ic.inline,
                              color: c.faint,
                            ),
                          ),
                        )
                      : null,
                ),
                const SizedBox(width: 8),
                BotAvatar(
                  botId: botId,
                  name: botName,
                  avatar: discText(bot, 'avatar'),
                  size: Ic.button,
                  call: model.rpc?.call,
                  lark: hasLark,
                ),
                const SizedBox(width: 8),
                Expanded(
                  child: Row(
                    children: [
                      Flexible(
                        child: Text(
                          botName,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: Fs.body,
                            fontWeight: showFoldedSignals && st.unread > 0
                                ? Fw.bold
                                : Fw.medium,
                            color: c.text,
                          ),
                        ),
                      ),
                      if (discText(bot, 'permission').isNotEmpty) ...[
                        const SizedBox(width: 6),
                        BotPolicyBadge(
                          key: ValueKey('home-bot-policy-$botId'),
                          permission: discText(bot, 'permission'),
                          sandbox: discText(bot, 'sandbox'),
                        ),
                      ],
                    ],
                  ),
                ),
                if (showFoldedSignals) ...[
                  if (st.waiting) ...[
                    const SizedBox(width: 6),
                    const StatusHex(state: AgentState.waiting, size: Ic.inline),
                  ] else if (st.working) ...[
                    const SizedBox(width: 6),
                    const StatusHex(state: AgentState.working, size: Ic.inline),
                  ] else if (st.taskUnread) ...[
                    const SizedBox(width: 6),
                    const StatusHex(state: AgentState.unread, size: Ic.inline),
                  ],
                  if (st.unread > 0) ...[
                    const SizedBox(width: 6),
                    _botUnreadCountText(c, st.unread),
                  ],
                ],
                if (botId.isNotEmpty) ...[
                  const SizedBox(width: 4),
                  IconButton(
                    key: ValueKey('home-bot-new-$botId'),
                    tooltip: l.botsNewParallelChat,
                    padding: const EdgeInsets.all(6),
                    constraints: const BoxConstraints(
                      minWidth: 32,
                      minHeight: 32,
                    ),
                    style: IconButton.styleFrom(
                      tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                    ),
                    onPressed: () {
                      _closeSwipe();
                      unawaited(_createBotParallelChat(context, item));
                    },
                    icon: ReiconView(
                      Reicons.add,
                      size: Ic.small,
                      color: c.muted,
                    ),
                  ),
                ],
              ],
            ),
          ),
        ),
      ),
    );

    return Column(
      key: ValueKey('home-bot-node-$botId'),
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        head,
        if (hasChildren)
          Fold(
            open: isOpen,
            child: Container(
              // 引导线左边缘落在父行折叠槽中线（8 + 16/2 = 16）
              margin: const EdgeInsets.fromLTRB(16, 2, 0, 4),
              padding: const EdgeInsets.only(left: 6),
              decoration: BoxDecoration(
                border: Border(left: BorderSide(color: c.line)),
              ),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  for (final ch in chats)
                    _homeBotChatSubRow(
                      context,
                      ch,
                      botId: botId,
                      botName: botName,
                      primaryKey: primaryKey,
                      now: now,
                    ),
                  for (final g in groups)
                    _homeBotGroupRow(context, g, botId: botId, now: now),
                  for (final bt in tasks)
                    _homeBotTaskSubRow(context, bt, now: now),
                ],
              ),
            ),
          ),
      ],
    );
  }

  Widget _botUnreadCountText(PosseColors c, int count) => Text(
    '$count',
    maxLines: 1,
    style: TextStyle(
      fontSize: Fs.small,
      fontWeight: Fw.medium,
      color: c.muted,
      fontFeatures: const [FontFeature.tabularFigures()],
    ),
  );

  /// 侧栏会话子行尾部信号（对齐桌面端 discRowStatusTail）：
  /// 待确认/工作中优先展示状态灯；静止态有未读时仅显示未读数，避免与相对时间粘连；全已读时显示相对耗时。
  Widget? _botDiscSubRowTail(
    BuildContext context,
    DiscJson disc, {
    required DateTime now,
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final unread = _discUnreadCount(disc);
    final waiting =
        discInt(disc, 'questions') +
            discInt(disc, 'requests') +
            discInt(disc, 'pendingPerms') +
            discInt(disc, 'liveWaiting') >
        0;
    final working = discInt(disc, 'active') > 0;
    final statusGlyph = waiting
        ? const StatusHex(state: AgentState.waiting, size: Ic.inline)
        : working
        ? const StatusHex(state: AgentState.working, size: Ic.inline)
        : null;
    if (statusGlyph != null || unread > 0) {
      return Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          ?statusGlyph,
          if (statusGlyph != null && unread > 0) const SizedBox(width: 6),
          if (unread > 0) _botUnreadCountText(c, unread),
        ],
      );
    }
    final at = discSummaryTime(disc);
    if (at == null) return null;
    return Text(
      agoText(l, at, now),
      maxLines: 1,
      style: TextStyle(
        fontSize: Fs.small,
        color: c.faint,
        fontFeatures: const [FontFeature.tabularFigures()],
      ),
    );
  }

  Widget _homeBotSubRowShell(
    BuildContext context, {
    Key? key,
    required Widget icon,
    required String title,
    bool bold = false,
    Widget? trailing,
    required VoidCallback onTap,
    VoidCallback? onLongPress,
  }) {
    final c = PosseColors.of(context);
    return Material(
      color: Colors.transparent,
      borderRadius: BorderRadius.circular(Rd.button),
      child: InkWell(
        key: key,
        borderRadius: BorderRadius.circular(Rd.button),
        onTap: onTap,
        onLongPress: onLongPress,
        child: ConstrainedBox(
          constraints: const BoxConstraints(minHeight: 40),
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 8),
            child: Row(
              children: [
                SizedBox(
                  width: Ic.medium,
                  height: Ic.medium,
                  child: Center(child: icon),
                ),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    title,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontSize: Fs.small,
                      fontWeight: bold ? Fw.bold : Fw.medium,
                      color: c.text,
                    ),
                  ),
                ),
                if (trailing != null) ...[const SizedBox(width: 8), trailing],
              ],
            ),
          ),
        ),
      ),
    );
  }

  Widget _homeBotChatSubRow(
    BuildContext context,
    DiscJson chat, {
    required String botId,
    required String botName,
    required String primaryKey,
    required DateTime now,
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final key = discText(chat, 'key');
    final unread = _discUnread(chat);
    final isLark = chat['lark'] == true;
    final title = botChatDisplayTitle(
      chat,
      botName: botName,
      primaryKey: primaryKey,
      mainLabel: l.botsMainChat,
      untitledLabel: l.botsUntitledChat,
    );
    return _homeBotSubRowShell(
      context,
      key: ValueKey('home-bot-chat-$key'),
      icon: isLark
          ? LarkIcon(size: Ic.inline, semanticsLabel: l.botLarkDm)
          : ReiconView(Reicons.chatSolid, size: Ic.inline, color: c.accent),
      title: title,
      bold: unread,
      trailing: _botDiscSubRowTail(context, chat, now: now),
      onTap: () =>
          unawaited(_openDiscussionRoom(context, chat, expandBotId: botId)),
    );
  }

  Widget _homeBotGroupRow(
    BuildContext context,
    DiscJson grp, {
    required String botId,
    required DateTime now,
  }) {
    final l = context.l10n;
    final disc = discMap(grp['discussion']);
    final key = discText(disc, 'key');
    final unread = _discUnread(disc);
    final chatName = discText(grp, 'chatName').trim();
    final title = chatName.isNotEmpty ? chatName : discText(disc, 'title');
    final isP2p = discText(disc, 'larkChatType') == 'p2p';
    return _homeBotSubRowShell(
      context,
      key: ValueKey(
        'home-bot-group-${discText(grp, 'botId')}-${discText(grp, 'chatId')}-$key',
      ),
      icon: LarkIcon(
        size: Ic.inline,
        semanticsLabel: isP2p ? l.botLarkDm : l.botLarkGroup,
      ),
      title: title,
      bold: unread,
      trailing: _botDiscSubRowTail(context, disc, now: now),
      onTap: () =>
          unawaited(_openDiscussionRoom(context, disc, expandBotId: botId)),
    );
  }

  Widget _homeBotTaskSubRow(
    BuildContext context,
    _HomeBotTask task, {
    required DateTime now,
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final state = _stateOf(task.tab);
    final activeState = switch (state) {
      AgentState.waiting ||
      AgentState.unread ||
      AgentState.working ||
      AgentState.tasks ||
      AgentState.starting => state,
      _ => null,
    };
    final trailing = activeState != null
        ? StatusHex(state: activeState, size: Ic.inline)
        : (task.createdAt != null
              ? Text(
                  agoText(l, task.createdAt!, now),
                  maxLines: 1,
                  style: TextStyle(
                    fontSize: Fs.small,
                    color: c.faint,
                    fontFeatures: const [FontFeature.tabularFigures()],
                  ),
                )
              : null);
    return _homeBotSubRowShell(
      context,
      key: ValueKey('home-bot-task-${task.tab.terminalId}'),
      icon: ReiconView(
        task.isSchedule ? Reicons.scheduleSolid : Reicons.terminalSolid,
        size: Ic.inline,
        color: c.accent,
      ),
      title: task.displayTitle,
      bold: state == AgentState.unread || state == AgentState.waiting,
      trailing: trailing,
      onTap: () {
        _closeSwipe();
        openSession(context, model, task.tab);
      },
      onLongPress: () {
        _closeSwipe();
        unawaited(_openSessionMoreFromRow(context, task.tab));
      },
    );
  }

  /// 未归属具体机器人的独立飞书群：左侧占位与机器人行折叠槽同宽，图标列与上方头像严格垂直对齐。
  Widget _homeOrphanLarkRow(
    BuildContext context,
    DiscJson disc, {
    required DateTime now,
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final key = discText(disc, 'key');
    final unread = _discUnread(disc);
    final isLark = disc['lark'] == true;
    final isP2p = discText(disc, 'larkChatType') == 'p2p';
    final chatName = discText(disc, 'larkChatName').trim();
    final title = chatName.isNotEmpty ? chatName : discText(disc, 'title');
    return Material(
      color: Colors.transparent,
      borderRadius: BorderRadius.circular(Rd.button),
      child: InkWell(
        key: ValueKey('home-bot-orphan-$key'),
        borderRadius: BorderRadius.circular(Rd.button),
        onTap: () => unawaited(_openDiscussionRoom(context, disc)),
        child: ConstrainedBox(
          constraints: const BoxConstraints(minHeight: 40),
          child: Padding(
            padding: const EdgeInsets.fromLTRB(8, 6, 6, 6),
            child: Row(
              children: [
                const SizedBox(width: Ic.small, height: Ic.small),
                const SizedBox(width: 8),
                SizedBox(
                  width: Ic.button,
                  height: Ic.button,
                  child: Center(
                    child: isLark
                        ? LarkIcon(
                            size: Ic.small,
                            semanticsLabel: isP2p
                                ? l.botLarkDm
                                : l.botLarkGroup,
                          )
                        : ReiconView(
                            Reicons.bot,
                            size: Ic.small,
                            color: c.accent,
                          ),
                  ),
                ),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    title,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontSize: Fs.body,
                      fontWeight: unread ? Fw.bold : Fw.medium,
                      color: c.text,
                    ),
                  ),
                ),
                if (_botDiscSubRowTail(context, disc, now: now)
                    case final tail?) ...[
                  const SizedBox(width: 8),
                  tail,
                ],
              ],
            ),
          ),
        ),
      ),
    );
  }

  Widget _homeLegacyDiscRow(BuildContext context, DiscJson disc) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final last = discMap(disc['last']);
    final unread = _discUnread(disc);
    final questions =
        discInt(disc, 'questions') +
            discInt(disc, 'requests') +
            discInt(disc, 'pendingPerms') +
            discInt(disc, 'liveWaiting') >
        0;
    final author = discText(last, 'authorName');
    final body = discText(last, 'body').replaceAll('\n', ' ');
    final preview = questions
        ? l.discWaiting
        : author.isEmpty
        ? body
        : '$author: $body';
    final state = questions
        ? AgentState.waiting
        : unread
        ? AgentState.unread
        : AgentState.none;
    return RowTile(
      indent: _dividerInset - 14,
      highlight: false,
      leading: SizedBox.square(
        dimension: _sessionTile,
        child: ReiconView(Reicons.bot, size: Ic.medium, color: c.accent),
      ),
      title: Text(
        discText(disc, 'title'),
        style: TextStyle(fontWeight: unread ? Fw.bold : Fw.medium),
      ),
      subtitle: preview.isEmpty
          ? null
          : Text(
              preview,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(color: questions ? c.honey : null),
            ),
      trailing: state == AgentState.none
          ? null
          : _botStateTrailing(context, state),
      onTap: () => unawaited(_openDiscussionRoom(context, disc)),
    );
  }

  Widget _botStateTrailing(BuildContext context, AgentState state) {
    final c = PosseColors.of(context);
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        if (state == AgentState.waiting)
          Padding(
            padding: const EdgeInsets.only(right: 6),
            child: Text(
              context.l10n.sessionStateWaiting,
              style: TextStyle(
                fontSize: Fs.small,
                fontWeight: Fw.medium,
                color: c.honey,
              ),
            ),
          ),
        StatusHex(state: state),
      ],
    );
  }

  List<Widget> _project(
    BuildContext context,
    String name,
    List<WorktreeRow> rows,
    int projectIndex, {
    required HomeSessionIndex treeIndex,
    required bool showDrafts,
    required bool showBots,
    required WorktreeRow? chatRow,
    required List<String> names,
    required Map<String, List<WorktreeRow>> projects,
    required Map<String, List<_HomeBotTask>> botTasksByBot,
    required Map<String, Set<String>> hiddenBotTasks,
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final displayTitle = rows.any((r) => r.isChat) ? l.homeDrafts : name;
    final collapsed = _dragFoldProjects || model.isCollapsed(name);
    Widget wrapProjectDrag(Widget header) => Builder(
      builder: (headerContext) => _ProjectDragStartListener(
        index: projectIndex,
        enabled: names.length > 1,
        onPrepare: (onReady) => _prepareProjectDrag(
          headerContext,
          projectIndex,
          showDrafts: showDrafts,
          showBots: showBots,
          chatRow: chatRow,
          names: names,
          projects: projects,
          botTasksByBot: botTasksByBot,
          hiddenBotTasks: hiddenBotTasks,
          onReady: onReady,
        ),
        onCancelPrepare: _releaseProjectDrag,
        child: header,
      ),
    );
    // 只有主工作区：项目这一行就是工作区，会话直接挂在下面
    if (rows.length == 1) {
      final row = rows.single;
      final sessionList = _sessionsWidget(context, row, treeIndex);
      return [
        // 仅在项目标题行挂项目拖拽，避免与下方会话行的长按排序抢手势。
        wrapProjectDrag(
          _ProjectHeader(
            name: displayTitle,
            icon: _projectIcon(c, row),
            subtitle: model.settings.projectMetaHidden ? null : _where(c, row),
            count: _workspaceVisibleLiveCount(row, hiddenBotTasks),
            expandable: sessionList != null,
            collapsed: collapsed,
            state: _projectState(rows, hiddenBotTasks: hiddenBotTasks),
            extraAction: _newSessionButton(
              context,
              key: ValueKey('new-session-${row.id}'),
              tooltip: l.sessionNew,
              onTap: () => showNewSession(context, model, worktree: row),
            ),
            onToggle: () {
              _closeSwipe();
              model.toggleProject(name);
            },
            onOpen: () {
              _closeSwipe();
              _openWorkspace(context, row);
            },
          ),
        ),
        ?sessionList,
      ];
    }
    final main = rows.firstWhere((r) => r.isMain, orElse: () => rows.first);
    return [
      wrapProjectDrag(
        _ProjectHeader(
          name: displayTitle,
          icon: _projectIcon(
            c,
            main,
            fallback: main.isChat ? Reicons.edit : Reicons.folder,
          ),
          subtitle: model.settings.projectMetaHidden || main.isChat
              ? null
              : Text(
                  tildePath(main.path),
                  style: mono(Fs.small, color: c.muted),
                ),
          count: rows.fold(
            0,
            (n, r) => n + _workspaceVisibleLiveCount(r, hiddenBotTasks),
          ),
          expandable: true,
          collapsed: collapsed,
          state: _projectState(rows, hiddenBotTasks: hiddenBotTasks),
          extraAction: _newSessionButton(
            context,
            key: ValueKey('new-session-project-$name'),
            tooltip: l.sessionNew,
            onTap: () => showNewSession(context, model, worktree: main),
          ),
          onToggle: () {
            _closeSwipe();
            model.toggleProject(name);
          },
          onOpen: () {
            _closeSwipe();
            _openWorkspace(context, main);
          },
        ),
      ),
      for (final row in rows)
        _workspace(context, row, treeIndex, hiddenBotTasks: hiddenBotTasks),
    ];
  }

  /// 项目行首的图标，照桌面侧栏：设了文字或图片就用它，否则是文件夹（草稿为写字笔）。
  Widget _projectIcon(
    PosseColors c,
    WorktreeRow? row, {
    ReiconData fallback = Reicons.folder,
  }) {
    if (row != null && row.iconText.isNotEmpty) {
      return SizedBox.square(
        dimension: Ic.button,
        child: FittedBox(
          fit: BoxFit.scaleDown,
          child: Text(
            row.iconText,
            maxLines: 1,
            style: TextStyle(fontSize: Ic.medium, color: c.accent, height: 1),
          ),
        ),
      );
    }
    if (row != null && row.iconImage.isNotEmpty) {
      if (model.projectIcon(row.iconImage) case final bytes?) {
        return ClipRRect(
          borderRadius: BorderRadius.circular(Rd.small),
          child: Image.memory(
            bytes,
            width: Ic.button,
            height: Ic.button,
            fit: BoxFit.contain,
            gaplessPlayback: true,
          ),
        );
      }
    }
    if (row != null) {
      if (Winkfold.parseRef(row.iconAvatar) case final it?) {
        return WinkfoldAvatar(
          item: it,
          size: Ic.button,
          round: false,
          radius: Rd.small,
        );
      }
      if (!row.isChat && row.projectId.isNotEmpty) {
        return WinkfoldAvatar(
          item: Winkfold.defaultFor(WinkfoldPack.defaultProject, row.projectId),
          size: Ic.button,
          round: false,
          radius: Rd.small,
        );
      }
    }
    // 描边图标四周有留白，画大 2 才和文字、图片图标一样大；占位仍是 Ic.button，项目名对齐
    return SizedBox.square(
      dimension: Ic.button,
      child: OverflowBox(
        maxWidth: Ic.button + 2,
        maxHeight: Ic.button + 2,
        child: ReiconView(fallback, size: Ic.button + 2, color: c.accent),
      ),
    );
  }

  /// 项目下面的一个工作区，与项目卡片共用纯底，靠轻微缩进与细分隔线区分层级；
  /// 名字和分支照桌面侧栏：分支和名字一样时不再写一遍；点这一行展开收起下面的会话，点右边的圆按钮进工作区页。
  Widget _workspace(
    BuildContext context,
    WorktreeRow row,
    HomeSessionIndex treeIndex, {
    Map<String, Set<String>> hiddenBotTasks = const {},
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final title = row.isMain ? l.workspaceMain : row.name;
    final branch = model.settings.workspaceMetaHidden || row.branch == title
        ? ''
        : row.branch;
    final sessionList = _sessionsWidget(
      context,
      row,
      treeIndex,
      treeBaseIndent: _workspaceIndent,
    );
    final collapsed = model.isWorkspaceCollapsed(row.id);
    final divider = Padding(
      padding: const EdgeInsets.only(left: _dividerInset),
      child: Divider(height: 1, thickness: 1, color: c.line),
    );
    return Column(
      children: [
        _ProjectHeader(
          indent: _workspaceIndent,
          name: title,
          // 照桌面侧栏：主工作区是房子，git worktree 是分支，同一目录上的文件夹工作区是文件夹
          icon: ReiconView(
            row.isMain
                ? Reicons.home
                : row.isWorktree
                ? Reicons.branch
                : Reicons.folder,
            size: Ic.button,
            color: c.accent,
          ),
          subtitle: branch.isEmpty
              ? null
              : Text(branch, style: mono(Fs.small, color: c.muted)),
          count: _workspaceVisibleLiveCount(row, hiddenBotTasks),
          expandable: sessionList != null,
          collapsed: collapsed,
          state: _projectState([row], hiddenBotTasks: hiddenBotTasks),
          extraAction: _newSessionButton(
            context,
            key: ValueKey('new-session-${row.id}'),
            tooltip: l.sessionNew,
            onTap: () => showNewSession(context, model, worktree: row),
          ),
          onToggle: () {
            _closeSwipe();
            model.toggleWorkspace(row.id);
          },
          onOpen: () {
            _closeSwipe();
            _openWorkspace(context, row);
          },
        ),
        Fold(
          open: !collapsed,
          child: sessionList == null
              ? const SizedBox.shrink()
              : Column(children: [divider, sessionList]),
        ),
      ],
    );
  }

  /// 项目里最需要注意的会话状态。收起时显示在项目行上，待处理不会被藏起来。
  AgentState _projectState(
    List<WorktreeRow> rows, {
    Map<String, Set<String>> hiddenBotTasks = const {},
  }) {
    var best = AgentState.none;
    // 照桌面 statusRank：待处理最要紧，其次是完成了还没看
    int rank(AgentState s) => switch (s) {
      AgentState.waiting => 6,
      AgentState.unread => 5,
      AgentState.working => 4,
      AgentState.tasks => 3,
      AgentState.background => 2,
      AgentState.starting => 1,
      _ => 0,
    };
    for (final row in rows) {
      for (final tab in _workspaceVisibleTabs(row.id, hiddenBotTasks)) {
        final state = _stateOf(tab);
        if (rank(state) > rank(best)) best = state;
      }
    }
    return best;
  }

  Widget _where(PosseColors c, WorktreeRow row) {
    if (row.branch.isEmpty) {
      return Text(tildePath(row.path), style: mono(Fs.small, color: c.muted));
    }
    return Row(
      children: [
        ReiconView(Reicons.branch, size: Ic.inline, color: c.muted),
        const SizedBox(width: 4),
        Flexible(
          child: Text(
            row.branch,
            overflow: TextOverflow.ellipsis,
            style: mono(Fs.small, color: c.muted),
          ),
        ),
      ],
    );
  }

  /// 会话的 agent 方块和工作区的描边图标一样大：每一级都缩进「图标 + 间距」，子级的图标对齐上一级的名字，
  /// 方块大了会显得比工作区高一级。
  static const _sessionTile = 22.0;

  /// 项目卡片里分隔线左边留出的宽度，对齐项目名。
  static const _dividerInset = 48.0;

  /// 多工作区下子工作区行的轻缩进：清晰区隔项目与工作区，同时为下方树线留足宽度。
  static const _workspaceIndent = 16.0;

  /// 工作区下的会话列表：按本地已存顺序建派发树，顶层会话多于一条时支持长按拖拽排序，
  /// 所有会话行（含子会话与跨工作区影子行）支持向左滑动露出操作按钮。
  Widget? _sessionsWidget(
    BuildContext context,
    WorktreeRow row,
    HomeSessionIndex treeIndex, {
    double treeBaseIndent = _workspaceIndent,
  }) {
    final tree = treeIndex.buildWorkspace(
      row,
      isCollapsed: model.isSessionTreeCollapsed,
      stateOf: _stateOf,
    );
    // 若同项目 worktree 的会话已全部作为影子行归入上方派发树，工作区保持简洁单行，不再拖出多余占位文字。
    if (tree.groups.isEmpty) return null;

    final roots = [for (final g in tree.groups) g.root];
    final groupByRoot = {for (final g in tree.groups) g.root.terminalId: g};
    // 存在派发树时启用紧凑层级起排（对齐工作区轻缩进），无派发树时保持原有项目名对齐。
    final baseIndent = tree.hasAnyTree ? treeBaseIndent : _dividerInset - 14;

    Widget buildGroup(SessionTab rootTab) {
      final group = groupByRoot[rootTab.terminalId];
      if (group == null) {
        return _swipeableSessionEntry(
          context,
          SessionTreeEntry(
            tab: rootTab,
            depth: 0,
            ancestorMore: const [],
            hasVisibleChildren: false,
          ),
          actionKey: '${row.id}::${rootTab.terminalId}',
          baseIndent: baseIndent,
        );
      }
      return _sessionTreeGroupWidget(
        context,
        group,
        keyPrefix: row.id,
        baseIndent: baseIndent,
      );
    }

    // 拖拽浮层直接渲染无侧滑、无树线的纯净主会话行，避免浮层拉高与组件键冲突。
    Widget buildProxyRow(SessionTab rootTab) {
      final group = groupByRoot[rootTab.terminalId];
      final entry =
          group?.entries.first ??
          SessionTreeEntry(
            tab: rootTab,
            depth: 0,
            ancestorMore: const [],
            hasVisibleChildren: false,
          );
      return _sessionRow(
        context,
        SessionTreeEntry(
          tab: entry.tab,
          depth: 0,
          ancestorMore: const [],
          hasVisibleChildren: false,
          totalDescendants: entry.totalDescendants,
          waitingDescendants: entry.waitingDescendants,
          fromProjectLabel: entry.fromProjectLabel,
        ),
        baseIndent: baseIndent,
        showTreeGuides: false,
      );
    }

    return _SessionReorderList(
      activeId: model.activeId ?? '',
      worktreeId: row.id,
      tabs: roots,
      dividerInset: _dividerInset,
      openSwipe: _openSwipe,
      outerScroll: _scroll,
      onReorder: (rootIds) {
        // 保存顶层会话顺序的同时，把同工作区被挂在树下的子会话附在后面保留下来。
        final allLocal = model.orderSessions(
          row.id,
          model.tabs[row.id] ?? const <SessionTab>[],
        );
        final seen = rootIds.toSet();
        final merged = [
          ...rootIds,
          for (final t in allLocal)
            if (seen.add(t.terminalId)) t.terminalId,
        ];
        model.setSessionOrder(row.id, merged);
      },
      rowBuilder: buildGroup,
      proxyRowBuilder: buildProxyRow,
    );
  }

  /// 生成会话行左滑露出的操作按钮；断线时不露出操作按钮。
  List<SwipeAction> _sessionSwipeActions(BuildContext context, SessionTab tab) {
    if (model.rpc == null) return const [];
    final l = context.l10n;
    final moreAction = SwipeAction(
      id: 'more',
      label: l.commonMore,
      icon: Reicons.more,
      neutral: true,
      onTap: () => unawaited(_openSessionMoreFromRow(context, tab)),
    );
    if (tab.parked) {
      if (!model.supportsPin) return [moreAction];
      return [
        moreAction,
        SwipeAction(
          id: 'open',
          label: l.sessionSwipeOpen,
          icon: Reicons.terminal,
          onTap: () => unawaited(_resumeParked(context, tab)),
        ),
        SwipeAction(
          id: 'unpin',
          label: l.sessionSwipeUnpin,
          icon: Reicons.pin,
          danger: true,
          onTap: () => unawaited(_unpinFromRow(context, tab)),
        ),
      ];
    }
    return [
      moreAction,
      // 仅在当前连接已确认支持 pin 能力时展示固定/取消固定，避免重连接管窗口向旧主机误发 terminal.pin。
      // 已固定但退回普通 shell 的会话（agent == null && pinned == true）也需保留取消固定入口。
      if ((tab.agent != null || tab.pinned) && model.supportsPin)
        SwipeAction(
          id: tab.pinned ? 'unpin' : 'pin',
          label: tab.pinned ? l.sessionSwipeUnpin : l.sessionSwipePin,
          icon: Reicons.pin,
          onTap: () {
            if (!model.supportsPin) return;
            unawaited(
              tab.pinned
                  ? _unpinFromRow(context, tab)
                  : pinSession(context, model, tab, pinned: true),
            );
          },
        ),
      SwipeAction(
        id: 'close',
        label: l.commonClose,
        icon: Reicons.close,
        danger: true,
        onTap: () => unawaited(closeSession(context, model, tab)),
      ),
    ];
  }

  Future<void> _openSessionMoreFromRow(
    BuildContext context,
    SessionTab tab,
  ) async {
    final nav = Navigator.of(context);
    final openedRpc = model.rpc;
    final latest =
        model.tabs[tab.worktreeId]
            ?.where((t) => t.terminalId == tab.terminalId)
            .firstOrNull ??
        tab;
    final action = await showSessionMore(
      context,
      tab: latest,
      showOpen: latest.parked,
      media: !latest.parked && hasMedia(latest),
      tools: !latest.parked && hasTools(latest),
      supportsPin: model.supportsPin,
      supportsRename: model.supportsRename,
      supportsRestart: model.supportsRestart,
      restarting: model.isRestarting(latest.terminalId),
    );
    if (action == null || !context.mounted) return;
    final current =
        model.tabs[latest.worktreeId]
            ?.where((t) => t.terminalId == latest.terminalId)
            .firstOrNull ??
        latest;
    if (action == 'copySessionId' ||
        action == 'copyRef' ||
        action == 'copyTerminalId' ||
        action == 'copyTaskId') {
      await handleSessionMoreAction(context, model, current, action);
      return;
    }
    if (!identical(openedRpc, model.rpc)) return;
    if (action == 'open') {
      await _resumeParked(context, current);
      return;
    }
    if (action == 'media') {
      nav.push(
        MaterialPageRoute<void>(
          builder: (_) => MediaScreen(model: model, tab: current),
        ),
      );
      return;
    }
    if (action == 'tools') {
      nav.push(
        MaterialPageRoute<void>(
          builder: (_) => ToolsScreen(model: model, tab: current),
        ),
      );
      return;
    }
    if (action == 'unpin' && !latest.parked && current.parked) return;
    await handleSessionMoreAction(context, model, current, action);
  }

  Future<void> _resumeParked(BuildContext context, SessionTab tab) async {
    final openedRpc = model.rpc;
    final err = await resumeParkedSession(model, tab, context.l10n);
    if (!context.mounted || !identical(openedRpc, model.rpc)) return;
    if (err != null) {
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(err)));
      return;
    }
    final live =
        model.tabs[tab.worktreeId]
            ?.where((t) => t.terminalId == tab.terminalId)
            .firstOrNull ??
        tab;
    openSession(context, model, live, direct: true);
  }

  Future<void> _unpinFromRow(BuildContext context, SessionTab tab) async {
    if (!model.supportsPin) return;
    final latest =
        model.tabs[tab.worktreeId]
            ?.where((t) => t.terminalId == tab.terminalId)
            .firstOrNull ??
        tab;
    // 滑开时未休眠却在等待期间被另一端休眠的会话，不借取消固定顺手删掉休眠记录。
    if (!tab.parked && latest.parked) return;
    await pinSession(
      context,
      model,
      latest,
      pinned: false,
      ifNotParked: !tab.parked,
    );
  }

  Widget _sessionTreeGroupWidget(
    BuildContext context,
    SessionTreeGroup group, {
    required String keyPrefix,
    double baseIndent = 0.0,
  }) {
    if (group.entries.length == 1) {
      final entry = group.entries.single;
      return _swipeableSessionEntry(
        context,
        entry,
        actionKey: '$keyPrefix::${entry.tab.terminalId}',
        baseIndent: baseIndent,
      );
    }
    return Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        for (final entry in group.entries)
          _swipeableSessionEntry(
            context,
            entry,
            actionKey:
                '$keyPrefix::${entry.isShadow ? 'shadow:' : ''}${entry.tab.terminalId}',
            baseIndent: baseIndent,
          ),
      ],
    );
  }

  Widget _swipeableSessionEntry(
    BuildContext context,
    SessionTreeEntry entry, {
    required String actionKey,
    double baseIndent = 0.0,
  }) {
    final child = _sessionRow(context, entry, baseIndent: baseIndent);
    // 用包含电脑、工作区与终端 ID 的 Key 绑定行状态，避免列表刷新复用同位置组件导致按钮回调串台。
    return SwipeActionRow(
      key: ValueKey('swipe::${model.activeId ?? ''}::$actionKey'),
      actionKey: actionKey,
      openKey: _openSwipe,
      actions: _sessionSwipeActions(context, entry.tab),
      child: child,
    );
  }

  /// 一个会话占一行；有派发树时左绘圆角连接线、副标题行首显示跨区/来源微标、主会话行尾附带折叠胶囊。
  Widget _sessionRow(
    BuildContext context,
    SessionTreeEntry entry, {
    double baseIndent = 0.0,
    bool showTreeGuides = true,
  }) {
    final tab = entry.tab;
    final c = PosseColors.of(context);
    final l = context.l10n;
    final String detail;
    if (model.rpc == null) {
      detail = l.homeWaitingConnection;
    } else if (tab.agent != null) {
      detail = sessionDetail(l, tab);
    } else {
      detail = tab.posse == 'lost' ? l.sessionDetailLost : l.sessionTerminal;
    }
    final waitingTextColor =
        tab.agent != null && _stateOf(tab) == AgentState.waiting
        ? c.honey
        : null;
    final subtitleText = entry.whereLabel == null
        ? detail
        : '${entry.whereLabel} · $detail';
    final Widget subtitle = switch ((
      entry.remoteLabel,
      entry.fromProjectLabel,
    )) {
      (final String tag, _) => _subtitleWithTag(
        context,
        tag: tag,
        icon: Reicons.branch,
        text: subtitleText,
        textColor: waitingTextColor,
      ),
      (_, final String fromProj) => _subtitleWithTag(
        context,
        tag: l.homeLinkedFromProject(fromProj),
        text: subtitleText,
        textColor: waitingTextColor,
      ),
      _ => Text(subtitleText, style: TextStyle(color: waitingTextColor)),
    };

    final stateTrailing = tab.agent == null || tab.parked
        ? null
        : _sessionState(context, tab);
    final foldChip = entry.totalDescendants > 0
        ? _linkedTreeChip(
            context,
            terminalId: tab.terminalId,
            total: entry.totalDescendants,
            waiting: entry.waitingDescendants,
          )
        : null;
    final Widget? trailing = switch ((foldChip, stateTrailing)) {
      (final Widget chip, final Widget st) => Row(
        mainAxisSize: MainAxisSize.min,
        children: [chip, const SizedBox(width: 6), st],
      ),
      (final Widget chip, null) => chip,
      (null, final Widget st) => st,
      (null, null) => null,
    };

    final row = RowTile(
      indent: SessionTreeMetrics.indentForDepth(
        entry.depth,
        baseIndent: baseIndent,
      ),
      highlight: false,
      leading: AgentTile(
        agent: tab.agent,
        size: entry.depth == 0 ? _sessionTile : Ic.medium,
        pinned: tab.pinned,
        parked: tab.parked,
        lark: tab.lark,
      ),
      title: Text(
        cleanTitle(tab.title),
        style: tab.parked ? TextStyle(color: c.muted) : null,
      ),
      subtitle: subtitle,
      trailing: trailing,
      onTap: () {
        _closeSwipe();
        openSession(context, model, tab);
      },
    );
    if (!showTreeGuides || (entry.depth == 0 && !entry.hasVisibleChildren)) {
      return row;
    }
    return CustomPaint(
      painter: SessionTreeGuidePainter(
        depth: entry.depth,
        ancestorMore: entry.ancestorMore,
        hasVisibleChildren: entry.hasVisibleChildren,
        // 预混合成不透明实色，避免分支交叉点叠色发亮。
        color: Color.alphaBlend(
          c.faint.withValues(alpha: c.dark ? 0.36 : 0.42),
          c.card,
        ),
        baseIndent: baseIndent,
      ),
      child: row,
    );
  }

  Widget _subtitleWithTag(
    BuildContext context, {
    required String tag,
    ReiconData? icon,
    required String text,
    Color? textColor,
  }) {
    final c = PosseColors.of(context);
    return Row(
      children: [
        Flexible(
          flex: 0,
          child: Container(
            padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
            decoration: BoxDecoration(
              color: c.fill,
              borderRadius: BorderRadius.circular(Rd.small),
            ),
            child: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                if (icon != null) ...[
                  ReiconView(icon, size: Ic.glyph, color: c.muted),
                  const SizedBox(width: 2),
                ],
                ConstrainedBox(
                  constraints: const BoxConstraints(maxWidth: 112),
                  child: Text(
                    tag,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: mono(Fs.tiny, color: c.muted),
                  ),
                ),
              ],
            ),
          ),
        ),
        const SizedBox(width: 6),
        Expanded(
          child: Text(
            text,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(color: textColor),
          ),
        ),
      ],
    );
  }

  Widget _linkedTreeChip(
    BuildContext context, {
    required String terminalId,
    required int total,
    required int waiting,
  }) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final collapsed = model.isSessionTreeCollapsed(terminalId);
    final hasAlert = waiting > 0;
    final fg = hasAlert ? c.honey : c.muted;
    final bg = hasAlert ? c.soft(c.honey) : c.fill;
    final label = collapsed && hasAlert
        ? l.homeLinkedWaitingBadge(total, waiting)
        : '$total';
    return Tooltip(
      message: collapsed
          ? l.homeLinkedExpandTip(total)
          : l.homeLinkedCollapseTip(total),
      child: Material(
        color: bg,
        borderRadius: BorderRadius.circular(Rd.pill),
        child: InkWell(
          key: ValueKey('linked-tree-toggle-$terminalId'),
          borderRadius: BorderRadius.circular(Rd.pill),
          onTap: () {
            _closeSwipe();
            model.toggleSessionTree(terminalId);
          },
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
            child: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                ReiconView(Reicons.branch, size: Ic.glyph, color: fg),
                const SizedBox(width: 4),
                Text(
                  label,
                  style: TextStyle(
                    fontSize: Fs.tiny,
                    fontWeight: Fw.bold,
                    color: fg,
                    fontFeatures: const [FontFeature.tabularFigures()],
                  ),
                ),
                const SizedBox(width: 2),
                AnimatedRotation(
                  turns: collapsed ? -0.25 : 0,
                  duration: reduceMotionOf(context)
                      ? Duration.zero
                      : const Duration(milliseconds: 160),
                  child: ReiconView(
                    Reicons.chevronDown,
                    size: Ic.glyph,
                    color: fg,
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  /// 「运行中」：所有项目的 agent 会话按派发树整组聚合在一张卡片里，整棵树按组内最高紧急度排序，
  /// 父子永不拆散，顺序稳定性见 [updateRunOrder]。
  Widget _running(BuildContext context, HomeSessionIndex treeIndex) {
    final c = PosseColors.of(context);
    final result = treeIndex.buildRunning(
      prevRootOrder: model.runOrder,
      stale: model.rpc == null || model.tabsStale,
      isCollapsed: model.isSessionTreeCollapsed,
      stateOf: _stateOf,
      rankOf: runRank,
      orderUpdater: updateRunOrder,
    );
    if (!(model.rpc == null || model.tabsStale) || model.runOrder != null) {
      model.runOrder = result.rootOrder;
    }
    return Section(
      inset: _dividerInset,
      margin: const EdgeInsets.fromLTRB(10, 0, 10, 10),
      children: result.groups.isEmpty
          ? [
              Padding(
                padding: const EdgeInsets.all(16),
                child: Text(
                  context.l10n.homeNoRunning,
                  style: TextStyle(fontSize: Fs.small, color: c.muted),
                ),
              ),
            ]
          : [
              for (final group in result.groups)
                _sessionTreeGroupWidget(context, group, keyPrefix: 'run'),
            ],
    );
  }

  /// 首页显示的会话状态。断线时手上的状态已经过时，一律不显示，等你处理的横幅、项目行和会话行一致。
  AgentState _stateOf(SessionTab tab) =>
      model.rpc == null ? AgentState.none : tab.shown;

  Widget _sessionState(BuildContext context, SessionTab tab) {
    final c = PosseColors.of(context);
    final state = _stateOf(tab);
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        if (state == AgentState.waiting)
          Padding(
            padding: const EdgeInsets.only(right: 6),
            child: Text(
              context.l10n.sessionStateWaiting,
              style: TextStyle(
                fontSize: Fs.small,
                fontWeight: Fw.medium,
                color: c.honey,
              ),
            ),
          ),
        StatusHex(state: state),
      ],
    );
  }
}

/// 同工作区内的会话拖拽排序列表：支持 Agent 会话与普通终端自由混排，
/// 拖拽期间冻结列表结构避免轮询增删触发 Duplicate GlobalKey，边缘自动滚动驱动首页列表。
class _SessionReorderList extends StatefulWidget {
  const _SessionReorderList({
    required this.activeId,
    required this.worktreeId,
    required this.tabs,
    required this.dividerInset,
    required this.openSwipe,
    required this.outerScroll,
    required this.onReorder,
    required this.rowBuilder,
    required this.proxyRowBuilder,
  });

  final String activeId;
  final String worktreeId;
  final List<SessionTab> tabs;
  final double dividerInset;
  final ValueNotifier<String?> openSwipe;
  final ScrollController outerScroll;
  final ValueChanged<List<String>> onReorder;
  final Widget Function(SessionTab tab) rowBuilder;
  final Widget Function(SessionTab tab) proxyRowBuilder;

  @override
  State<_SessionReorderList> createState() => _SessionReorderListState();
}

class _SessionReorderListState extends State<_SessionReorderList> {
  /// 拖拽与落位动画期间冻结的有序会话快照，确保浮层退场前列表项数量与 Key 稳定。
  List<SessionTab>? _dragTabs;
  String? _dragActiveId;
  int _dragToken = 0;
  Timer? _autoScrollTimer;
  double _autoScrollDelta = 0;

  static const _edgeZone = 72.0;

  @override
  void didUpdateWidget(_SessionReorderList old) {
    super.didUpdateWidget(old);
    if (old.worktreeId != widget.worktreeId ||
        old.activeId != widget.activeId) {
      _stopAutoScroll();
      _dragToken++;
      _dragTabs = null;
      _dragActiveId = null;
    }
  }

  @override
  void dispose() {
    _stopAutoScroll();
    super.dispose();
  }

  void _stopAutoScroll() {
    _autoScrollTimer?.cancel();
    _autoScrollTimer = null;
    _autoScrollDelta = 0;
  }

  /// 在浮层真正从 Overlay 退场（dispose）后解冻列表结构；
  /// 按 [token] 校验只释放对应那一轮拖拽，且避开在 dispose 期间同步 setState。
  void _releaseDrag(int token) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || token != _dragToken) return;
      if (_dragTabs != null || _dragActiveId != null) {
        setState(() {
          _dragTabs = null;
          _dragActiveId = null;
        });
      }
    });
  }

  void _updateAutoScroll(Offset globalPos) {
    if (_dragTabs == null || !widget.outerScroll.hasClients) {
      _stopAutoScroll();
      return;
    }
    final pos = widget.outerScroll.position;
    final ctx = pos.context.storageContext;
    final box = ctx.findRenderObject();
    if (box is! RenderBox || !box.hasSize) return;
    final topLeft = box.localToGlobal(Offset.zero);
    final top = topLeft.dy;
    final bottom = top + box.size.height;
    double delta = 0;
    if (globalPos.dy < top + _edgeZone) {
      final ratio = ((top + _edgeZone - globalPos.dy) / _edgeZone).clamp(
        0.0,
        1.0,
      );
      delta = -(4.0 + 10.0 * ratio);
    } else if (globalPos.dy > bottom - _edgeZone) {
      final ratio = ((globalPos.dy - (bottom - _edgeZone)) / _edgeZone).clamp(
        0.0,
        1.0,
      );
      delta = 4.0 + 10.0 * ratio;
    }
    if (delta == 0) {
      _stopAutoScroll();
      return;
    }
    _autoScrollDelta = delta;
    _autoScrollTimer ??= Timer.periodic(const Duration(milliseconds: 16), (_) {
      if (!mounted || _dragTabs == null || !widget.outerScroll.hasClients) {
        _stopAutoScroll();
        return;
      }
      final p = widget.outerScroll.position;
      final next = (p.pixels + _autoScrollDelta).clamp(
        p.minScrollExtent,
        p.maxScrollExtent,
      );
      if (next != p.pixels) {
        widget.outerScroll.jumpTo(next);
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final activeTabs = _dragTabs ?? widget.tabs;
    final latestById = {for (final t in widget.tabs) t.terminalId: t};
    SessionTab liveTab(SessionTab snap) => latestById[snap.terminalId] ?? snap;

    return Listener(
      behavior: HitTestBehavior.translucent,
      onPointerMove: (e) {
        if (_dragTabs != null) _updateAutoScroll(e.position);
      },
      onPointerUp: (_) => _stopAutoScroll(),
      onPointerCancel: (_) => _stopAutoScroll(),
      child: ReorderableListView.builder(
        key: ValueKey('sessions-reorder-${widget.worktreeId}'),
        shrinkWrap: true,
        primary: false,
        padding: EdgeInsets.zero,
        physics: const NeverScrollableScrollPhysics(),
        buildDefaultDragHandles: false,
        itemCount: activeTabs.length,
        onReorderStart: (_) {
          if (widget.openSwipe.value != null) widget.openSwipe.value = null;
          unawaited(HapticFeedback.mediumImpact());
          setState(() {
            _dragToken++;
            _dragTabs = List.of(widget.tabs);
            _dragActiveId = widget.activeId;
          });
        },
        onReorderEnd: (_) => _stopAutoScroll(),
        proxyDecorator: (child, index, animation) {
          final token = _dragToken;
          final proxyChild = index >= 0 && index < activeTabs.length
              ? widget.proxyRowBuilder(liveTab(activeTabs[index]))
              : child;
          return _DragProxyObserver(
            onDispose: () => _releaseDrag(token),
            child: AnimatedBuilder(
              animation: animation,
              builder: (context, child) {
                final t = Curves.easeOut.transform(animation.value);
                return Transform.scale(
                  scale: 1 + 0.02 * t,
                  child: Material(
                    color: c.card,
                    elevation: 6 * t,
                    shadowColor: PosseColors.lift,
                    shape: RoundedRectangleBorder(
                      borderRadius: BorderRadius.circular(Rd.card),
                      side: BorderSide(color: c.line),
                    ),
                    clipBehavior: Clip.antiAlias,
                    child: child,
                  ),
                );
              },
              child: proxyChild,
            ),
          );
        },
        onReorderItem: (from, to) {
          final token = _dragToken;
          if (from == to) {
            _releaseDrag(token);
            return;
          }
          if (_dragActiveId != null && _dragActiveId != widget.activeId) {
            _releaseDrag(token);
            return;
          }
          final base = List.of(_dragTabs ?? widget.tabs);
          if (from < 0 || from >= base.length || to < 0 || to >= base.length) {
            _releaseDrag(token);
            return;
          }
          final moved = base.removeAt(from);
          base.insert(to, moved);
          if (_dragTabs != null) {
            _dragTabs = base;
          }
          // 结合最新会话列表：剔除拖拽期间已关闭的，新出现的追加到末尾。
          final liveIds = {for (final t in widget.tabs) t.terminalId};
          final nextIds = <String>[
            for (final t in base)
              if (liveIds.contains(t.terminalId)) t.terminalId,
          ];
          final seen = nextIds.toSet();
          for (final t in widget.tabs) {
            if (seen.add(t.terminalId)) nextIds.add(t.terminalId);
          }
          _releaseDrag(token);
          if (nextIds.isNotEmpty) {
            widget.onReorder(nextIds);
          }
        },
        itemBuilder: (context, i) {
          final tab = liveTab(activeTabs[i]);
          return KeyedSubtree(
            key: ValueKey(tab.terminalId),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                if (i > 0)
                  Padding(
                    padding: EdgeInsets.only(left: widget.dividerInset),
                    child: Divider(height: 1, thickness: 1, color: c.line),
                  ),
                ReorderableDelayedDragStartListener(
                  index: i,
                  enabled: activeTabs.length > 1,
                  child: widget.rowBuilder(tab),
                ),
              ],
            ),
          );
        },
      ),
    );
  }
}

/// 监听拖拽浮层从 Overlay 移除的精确生命周期，替代固定延迟猜测。
class _DragProxyObserver extends StatefulWidget {
  const _DragProxyObserver({required this.onDispose, required this.child});

  final VoidCallback onDispose;
  final Widget child;

  @override
  State<_DragProxyObserver> createState() => _DragProxyObserverState();
}

class _DragProxyObserverState extends State<_DragProxyObserver> {
  @override
  void dispose() {
    widget.onDispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => widget.child;
}

/// 项目卡片的长按拖拽启动器：长按命中后先通过 [onPrepare] 把展开项目收成单行、
/// 等下一帧拿到紧凑高度再交给 [SliverReorderableList] 起拖，避免浮层和空档沿用展开前的超大高度。
class _ProjectDragStartListener extends ReorderableDragStartListener {
  const _ProjectDragStartListener({
    required super.child,
    required super.index,
    required this.onPrepare,
    required this.onCancelPrepare,
    super.enabled,
  });

  final int Function(VoidCallback onReady) onPrepare;
  final ValueChanged<int> onCancelPrepare;

  @override
  MultiDragGestureRecognizer createRecognizer() {
    return _PreparedDelayedMultiDragRecognizer(
      onPrepare: onPrepare,
      onCancelPrepare: onCancelPrepare,
      debugOwner: this,
    );
  }
}

class _PreparedDelayedMultiDragRecognizer extends MultiDragGestureRecognizer {
  _PreparedDelayedMultiDragRecognizer({
    required this.onPrepare,
    required this.onCancelPrepare,
    super.debugOwner,
  });

  final int Function(VoidCallback onReady) onPrepare;
  final ValueChanged<int> onCancelPrepare;

  @override
  MultiDragPointerState createNewPointerState(PointerDownEvent event) {
    return _PreparedDelayedPointerState(
      event.position,
      kLongPressTimeout,
      event.kind,
      gestureSettings,
      onPrepare: onPrepare,
      onCancelPrepare: onCancelPrepare,
    );
  }

  @override
  String get debugDescription => 'prepared delayed multidrag';
}

class _PreparedDelayedPointerState extends MultiDragPointerState {
  _PreparedDelayedPointerState(
    super.initialPosition,
    Duration delay,
    super.kind,
    super.gestureSettings, {
    required this.onPrepare,
    required this.onCancelPrepare,
  }) {
    _timer = Timer(delay, _delayPassed);
  }

  final int Function(VoidCallback onReady) onPrepare;
  final ValueChanged<int> onCancelPrepare;

  Timer? _timer;
  GestureMultiDragStartCallback? _starter;
  int? _token;
  var _preparing = false;
  var _ready = false;
  var _started = false;
  var _disposed = false;

  void _delayPassed() {
    _timer = null;
    if (_disposed) return;
    _preparing = true;
    resolve(GestureDisposition.accepted);
    if (_disposed) return;
    _token = onPrepare(_markReady);
  }

  void _markReady() {
    if (_disposed || _started) return;
    _preparing = false;
    _ready = true;
    final starter = _starter;
    if (starter != null) {
      _started = true;
      _starter = null;
      starter(initialPosition);
    }
  }

  void _ensureTimerStopped() {
    _timer?.cancel();
    _timer = null;
  }

  @override
  void accepted(GestureMultiDragStartCallback starter) {
    if (_disposed || _started) return;
    if (_ready) {
      _started = true;
      starter(initialPosition);
    } else {
      _starter = starter;
    }
  }

  @override
  void checkForResolutionAfterMove() {
    if (_timer == null) return;
    if (pendingDelta!.distance > computeHitSlop(kind, gestureSettings)) {
      resolve(GestureDisposition.rejected);
      _ensureTimerStopped();
    }
  }

  @override
  void dispose() {
    _disposed = true;
    _ensureTimerStopped();
    final token = _token;
    if (_preparing && !_started && token != null) {
      onCancelPrepare(token);
    }
    super.dispose();
  }
}

/// 首页的项目行（也用作有多个工作区时的工作区行）：点这一行展开收起下面的工作区和会话，点右边的圆按钮进项目详情。
/// 下面没有东西可展开时，点这一行也进详情。
class _ProjectHeader extends StatelessWidget {
  const _ProjectHeader({
    required this.name,
    required this.icon,
    this.subtitle,
    required this.count,
    required this.expandable,
    required this.collapsed,
    required this.state,
    this.indent = 0,
    this.extraAction,
    required this.onToggle,
    this.onOpen,
  });

  final String name;
  final Widget icon;

  /// 分支或路径；设置里隐藏了时为空，只留名字。
  final Widget? subtitle;
  final int count;
  final bool expandable;
  final bool collapsed;
  final AgentState state;
  final double indent;
  final Widget? extraAction;
  final VoidCallback onToggle;
  final VoidCallback? onOpen;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return InkWell(
      onTap: expandable ? onToggle : onOpen,
      highlightColor: Colors.transparent,
      splashColor: Colors.transparent,
      child: ConstrainedBox(
        constraints: const BoxConstraints(minHeight: 60),
        child: Padding(
          padding: EdgeInsets.fromLTRB(14 + indent, 10, 10, 10),
          child: Row(
            children: [
              icon,
              const SizedBox(width: 12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Flexible(
                          child: Text(
                            name,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              fontSize: Fs.body,
                              fontWeight: Fw.medium,
                              color: c.text,
                            ),
                          ),
                        ),
                        if (expandable)
                          AnimatedRotation(
                            turns: collapsed ? -0.25 : 0,
                            // 和下面的 Fold 同时转完
                            duration: const Duration(milliseconds: 220),
                            child: ReiconView(
                              Reicons.chevronDown,
                              size: Ic.medium,
                              color: c.faint,
                            ),
                          ),
                      ],
                    ),
                    if (subtitle case final sub?) ...[
                      const SizedBox(height: 2),
                      DefaultTextStyle.merge(
                        style: TextStyle(fontSize: Fs.small, color: c.muted),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        child: sub,
                      ),
                    ],
                  ],
                ),
              ),
              if (collapsed && hasGlyph(state)) ...[
                const SizedBox(width: 8),
                StatusHex(state: state),
              ],
              if (count > 0) ...[
                const SizedBox(width: 8),
                // 无右侧圆形动作按钮时把计数居中放进同宽 32px 槽位，与草稿/项目卡片最右按钮及子行「+」垂线对齐
                if (extraAction == null && onOpen == null)
                  ConstrainedBox(
                    constraints: const BoxConstraints(minWidth: 32),
                    child: Center(
                      child: Text(
                        '$count',
                        style: TextStyle(
                          fontSize: Fs.small,
                          color: c.faint,
                          fontFeatures: const [FontFeature.tabularFigures()],
                        ),
                      ),
                    ),
                  )
                else
                  Text(
                    '$count',
                    style: TextStyle(
                      fontSize: Fs.small,
                      color: c.faint,
                      fontFeatures: const [FontFeature.tabularFigures()],
                    ),
                  ),
              ],
              if (extraAction case final action?) ...[
                const SizedBox(width: 8),
                action,
              ],
              if (onOpen case final open?) ...[
                const SizedBox(width: 8),
                // 进详情的按钮单独一块点击区，和展开收起分开
                Material(
                  color: c.fill,
                  shape: const CircleBorder(),
                  child: InkWell(
                    customBorder: const CircleBorder(),
                    onTap: open,
                    child: SizedBox.square(
                      dimension: 32,
                      child: ReiconView(
                        Reicons.chevronRight,
                        size: Ic.medium,
                        color: c.muted,
                      ),
                    ),
                  ),
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}

/// 有会话等你处理时在最上面提醒一句。
class _WaitingBanner extends StatelessWidget {
  const _WaitingBanner({required this.count});

  final int count;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Container(
      // 和下面的用量条、项目卡片同宽
      margin: const EdgeInsets.fromLTRB(10, 0, 10, 10),
      padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 12),
      decoration: BoxDecoration(
        color: c.soft(c.honey),
        borderRadius: BorderRadius.circular(Rd.card),
      ),
      child: Row(
        children: [
          const StatusHex(state: AgentState.waiting, size: Ic.medium),
          const SizedBox(width: 10),
          Text(
            context.l10n.homeWaitingBanner(count),
            style: TextStyle(
              fontSize: Fs.body,
              fontWeight: Fw.medium,
              color: c.honey,
            ),
          ),
        ],
      ),
    );
  }
}

/// 首页列表上面浮着的报错（连着电脑时刷新失败之类）。断线不在这里说，电脑胶囊会写。
/// 浮在上面、不拦点击，出现和消失都不挤动列表。
class _FloatingError extends StatelessWidget {
  const _FloatingError({required this.model});

  final PosseAppModel model;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final error = model.rpc == null || model.connecting || model.error == null
        ? null
        : friendlyError(model.error!, context.l10n);
    return IgnorePointer(
      child: Center(
        child: AnimatedSwitcher(
          duration: const Duration(milliseconds: 220),
          switchInCurve: Curves.easeOutCubic,
          switchOutCurve: Curves.easeInCubic,
          transitionBuilder: (child, animation) => FadeTransition(
            opacity: animation,
            child: SlideTransition(
              position: Tween(
                begin: const Offset(0, -0.4),
                end: Offset.zero,
              ).animate(animation),
              child: child,
            ),
          ),
          child: error == null
              ? const SizedBox.shrink(key: ValueKey('none'))
              : Container(
                  key: ValueKey(error),
                  padding: const EdgeInsets.symmetric(
                    horizontal: 14,
                    vertical: 8,
                  ),
                  decoration: BoxDecoration(
                    color: c.raised,
                    borderRadius: BorderRadius.circular(Rd.pill),
                    border: Border.all(color: c.line),
                    boxShadow: [
                      BoxShadow(
                        color: c.shadow,
                        blurRadius: 12,
                        offset: const Offset(0, 3),
                      ),
                    ],
                  ),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      ReiconView(
                        Reicons.error,
                        size: Ic.small,
                        color: c.danger,
                      ),
                      const SizedBox(width: 8),
                      Flexible(
                        child: Text(
                          error,
                          maxLines: 2,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: Fs.small,
                            height: Lh.title,
                            color: c.danger,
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

/// 标题旁的电脑胶囊：连着时是电脑名；断线重连时换成琥珀色的转圈和完整的状态，胶囊跟着放大，连上后缩回去；
/// 连不上、停下等重试时是红点，和页面中间的报错一致。
class _ConnectionLine extends StatelessWidget {
  const _ConnectionLine({required this.model});

  final PosseAppModel model;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    // 主动断开的不算掉线：灰点加「已断开」，不转圈
    final off = model.disconnected && !model.connecting;
    final failed = model.failed;
    final offline = !off && !failed && (model.rpc == null || model.connecting);
    final l = context.l10n;
    final current = model.current;
    final name = current == null ? null : model.labelOf(current, l);
    final text = model.connecting
        ? l.homeConnecting
        : off
        ? (name == null ? l.homeDisconnected : l.homeDisconnectedNamed(name))
        : failed
        ? (name == null ? l.homeFailed : l.homeFailedNamed(name))
        : offline
        ? l.homeReconnecting
        : model.labelOf(model.current, l);
    return AnimatedSize(
      duration: const Duration(milliseconds: 260),
      curve: Curves.easeOutCubic,
      alignment: Alignment.centerLeft,
      child: AnimatedSwitcher(
        duration: const Duration(milliseconds: 200),
        layoutBuilder: (current, previous) => Stack(
          alignment: Alignment.centerLeft,
          children: [...previous, ?current],
        ),
        child: Row(
          key: ValueKey(text),
          mainAxisSize: MainAxisSize.min,
          children: [
            if (offline)
              HexSpinner(size: Ic.glyph, color: c.honey)
            else
              Container(
                width: 7,
                height: 7,
                decoration: BoxDecoration(
                  color: off
                      ? c.faint
                      : failed
                      ? c.danger
                      : c.sage,
                  shape: BoxShape.circle,
                ),
              ),
            const SizedBox(width: 6),
            Flexible(
              child: Text(
                text,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: Fs.small,
                  color: offline
                      ? c.honey
                      : failed
                      ? c.danger
                      : c.muted,
                ),
              ),
            ),
            ReiconView(Reicons.chevronDown, size: Ic.small, color: c.faint),
          ],
        ),
      ),
    );
  }
}

/// 配对过的电脑：点一台切过去，长按改名或忘掉它，底下扫码再加一台。同一时间只连一台。
class _ComputerSheet extends StatelessWidget {
  const _ComputerSheet({
    required this.model,
    required this.onAdd,
    required this.onDesk,
    required this.onHostDetails,
    required this.onConnectRemote,
    required this.onRefreshRemote,
  });

  final PosseAppModel model;
  final VoidCallback onAdd;
  final VoidCallback onDesk;
  final VoidCallback onHostDetails;
  final void Function(RemoteHostSummary host) onConnectRemote;
  final void Function(RemoteHostSummary host, SavedComputer existing)
  onRefreshRemote;

  /// 长按一台电脑：经主 Mac 刷新连接信息（若关联）、改名或者忘掉它。
  Future<void> _actions(BuildContext context, SavedComputer computer) async {
    final linked = model.linkedRemoteHostFor(computer);
    final action = await showModalBottomSheet<String>(
      context: context,
      showDragHandle: true,
      isScrollControlled: true,
      useSafeArea: true,
      builder: (sheet) {
        final c = PosseColors.of(sheet);
        final sl = sheet.l10n;
        final bottom = MediaQuery.paddingOf(sheet).bottom;
        final mainLabel = model.labelOf(model.current, sl);
        return SingleChildScrollView(
          padding: EdgeInsets.only(bottom: bottom),
          child: Section(
            title: model.labelOf(computer, sl),
            inset: 48,
            children: [
              if (linked != null)
                RowTile(
                  chevron: false,
                  leading: ReiconView(
                    Reicons.refresh,
                    size: Ic.button,
                    color: c.accent,
                  ),
                  title: Text(sl.remoteRefreshViaHost(mainLabel)),
                  onTap: () => Navigator.of(sheet).pop('refresh'),
                ),
              RowTile(
                chevron: false,
                leading: ReiconView(
                  Reicons.edit,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(context.l10n.homeRename),
                onTap: () => Navigator.of(sheet).pop('rename'),
              ),
              RowTile(
                chevron: false,
                leading: ReiconView(
                  Reicons.linkOff,
                  size: Ic.button,
                  color: c.danger,
                ),
                title: Text(
                  context.l10n.homeForgetComputer,
                  style: TextStyle(color: c.danger),
                ),
                onTap: () => Navigator.of(sheet).pop('remove'),
              ),
            ],
          ),
        );
      },
    );
    if (!context.mounted) return;
    switch (action) {
      case 'refresh':
        final live = model.linkedRemoteHostFor(computer);
        if (live != null) onRefreshRemote(live, computer);
      case 'rename':
        await _rename(context, computer);
      case 'remove':
        await _remove(context, computer);
    }
  }

  Future<void> _rename(BuildContext context, SavedComputer computer) async {
    final name = await showPosseDialog<String>(
      context: context,
      builder: (_) => _RenameDialog(computer: computer),
    );
    if (name != null) model.renameComputer(computer.id, name);
  }

  Future<void> _remove(BuildContext context, SavedComputer computer) async {
    final l = context.l10n;
    final ok = await showPosseConfirm(
      context,
      title: l.homeForgetConfirm(model.labelOf(computer, l)),
      body: l.homeForgetBody,
      confirm: l.homeForget,
      tone: ConfirmTone.danger,
    );
    if (ok) await model.removeComputer(computer.id);
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return ListenableBuilder(
      listenable: model,
      builder: (context, _) {
        final l = context.l10n;
        final active = model.activeId;
        final list = Section(
          inset: 50,
          children: [
            if (deskSupported &&
                model.settings.deskWatch &&
                model.currentDeskSupported)
              RowTile(
                leading: ReiconView(
                  Reicons.desktop,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(l.homeRemoteDesktop),
                onTap: onDesk,
              ),
            if (model.rpc != null)
              RowTile(
                leading: ReiconView(
                  Reicons.info,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(l.hostDetailsTitle),
                onTap: onHostDetails,
              ),
            for (final computer in model.computers)
              RowTile(
                chevron: false,
                leading: ReiconView(
                  computerIcon(computer),
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(model.labelOf(computer, l)),
                // 连着的那台写实际连上的地址，其余写配对码里的主地址
                subtitle: Text(
                  computerSubtitle(
                    l,
                    computer,
                    computer.id == active && model.connectedUrl != null
                        ? hostOf(l, model.connectedUrl) ?? ''
                        : computerEndpoint(computer, l),
                  ),
                  style: mono(Fs.small, color: c.muted),
                ),
                trailing: computer.id == active
                    ? (model.connecting
                          ? const HexSpinner(size: Ic.medium)
                          : ReiconView(Reicons.check, color: c.accent))
                    : null,
                onTap: () {
                  Navigator.of(context).pop();
                  model.switchTo(computer.id);
                },
                onLongPress: () => _actions(context, computer),
              ),
          ],
        );
        final remoteHosts = model.currentRemoteSupported
            ? model.remoteHosts
            : const <RemoteHostSummary>[];
        final showRemoteSection =
            model.currentRemoteSupported &&
            (remoteHosts.isNotEmpty ||
                model.remoteHostsLoading ||
                model.remoteHostsError != null);
        final mainLabel = model.labelOf(model.current, l);
        final listContent = Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            list,
            if (showRemoteSection)
              Section(
                title: l.remoteHostsSectionTitle(mainLabel),
                trailing: model.remoteHostsLoading
                    ? const HexSpinner(size: Ic.inline)
                    : InkWell(
                        key: const Key('remote-hosts-sync'),
                        borderRadius: BorderRadius.circular(Rd.small),
                        onTap: () => unawaited(model.refreshRemoteHosts()),
                        child: Padding(
                          padding: const EdgeInsets.symmetric(
                            horizontal: 4,
                            vertical: 2,
                          ),
                          child: Row(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              ReiconView(
                                Reicons.refresh,
                                size: Ic.inline,
                                color: c.muted,
                              ),
                              const SizedBox(width: 4),
                              Text(
                                l.remoteHostsSync,
                                style: TextStyle(
                                  fontSize: Fs.small,
                                  fontWeight: Fw.medium,
                                  color: c.muted,
                                ),
                              ),
                            ],
                          ),
                        ),
                      ),
                inset: 50,
                children: [
                  if (model.remoteHostsLoading && remoteHosts.isEmpty)
                    RowTile(
                      chevron: false,
                      leading: const HexSpinner(size: Ic.medium),
                      title: Text(
                        l.remoteHostsLoading,
                        style: TextStyle(color: c.muted),
                      ),
                    )
                  else if (model.remoteHostsError != null &&
                      remoteHosts.isEmpty)
                    RowTile(
                      chevron: false,
                      leading: ReiconView(
                        Reicons.refresh,
                        size: Ic.button,
                        color: c.muted,
                      ),
                      title: Text(friendlyError(model.remoteHostsError!, l)),
                      onTap: () => unawaited(model.refreshRemoteHosts()),
                    )
                  else ...[
                    if (model.remoteHostsError != null)
                      RowTile(
                        chevron: false,
                        leading: ReiconView(
                          Reicons.refresh,
                          size: Ic.button,
                          color: c.muted,
                        ),
                        title: Text(friendlyError(model.remoteHostsError!, l)),
                        onTap: () => unawaited(model.refreshRemoteHosts()),
                      ),
                    for (final host in remoteHosts)
                      Builder(
                        builder: (context) {
                          final paired = model.pairedComputerForRemoteHost(
                            host,
                          );
                          if (paired != null) {
                            final pairedLabel = model.labelOf(paired, l);
                            final sub = pairedLabel != host.displayName
                                ? l.homeHostSubtitleWithTag(
                                    host.displayTarget,
                                    pairedLabel,
                                  )
                                : host.displayTarget;
                            return RowTile(
                              chevron: false,
                              leading: RemoteHostAvatar(
                                id: host.id,
                                name: host.name,
                                target: host.target,
                                icon: host.icon,
                                avatar: host.avatar,
                                size: Ic.button,
                              ),
                              title: Text(host.displayName),
                              subtitle: Text(
                                sub,
                                style: mono(Fs.small, color: c.muted),
                              ),
                              trailing: Text(
                                l.remoteHostPaired,
                                style: TextStyle(
                                  fontSize: Fs.small,
                                  color: c.muted,
                                ),
                              ),
                              onTap: () {
                                Navigator.of(context).pop();
                                model.switchTo(paired.id);
                              },
                              onLongPress: () => _actions(context, paired),
                            );
                          }
                          return RowTile(
                            leading: RemoteHostAvatar(
                              id: host.id,
                              name: host.name,
                              target: host.target,
                              icon: host.icon,
                              avatar: host.avatar,
                              size: Ic.button,
                            ),
                            title: Text(host.displayName),
                            subtitle: Text(
                              host.displayTarget,
                              style: mono(Fs.small, color: c.muted),
                            ),
                            onTap: () => onConnectRemote(host),
                          );
                        },
                      ),
                  ],
                ],
              ),
          ],
        );
        final footer = [
          if (model.error != null) NoticeBar(friendlyError(model.error!, l)),
          // 连着或正在连时可以主动断开：配对留着，点上面的电脑或首页的重新连接再连
          if (model.rpc != null || model.connecting)
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
              child: OutlinedButton.icon(
                onPressed: () {
                  Navigator.of(context).pop();
                  unawaited(model.disconnect());
                },
                icon: const ReiconView(Reicons.linkOff, size: Ic.medium),
                label: Text(l.homeDisconnect),
              ),
            ),
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
            child: FilledButton.icon(
              onPressed: onAdd,
              icon: const ReiconView(Reicons.qrScan, size: Ic.medium),
              label: Text(l.homeScanToAdd),
            ),
          ),
          Padding(
            padding: EdgeInsets.only(
              bottom: 8 + MediaQuery.paddingOf(context).bottom,
            ),
            child: Text(
              l.homeLongPressHint,
              textAlign: TextAlign.center,
              style: TextStyle(fontSize: Fs.small, color: c.muted),
            ),
          ),
        ];
        return LayoutBuilder(
          builder: (context, box) {
            // 横屏只有三百多高，按钮固定的话列表会被压成 0：高度不够时整张一起滚
            if (!box.hasBoundedHeight || box.maxHeight < _sheetPinnedHeight) {
              return SingleChildScrollView(
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [listContent, ...footer],
                ),
              );
            }
            return Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Flexible(child: SingleChildScrollView(child: listContent)),
                ...footer,
              ],
            );
          },
        );
      },
    );
  }
}

/// 电脑列表弹窗至少这么高才固定底下的按钮、只滚列表：按钮和提示约占 200，列表至少留两行。
const _sheetPinnedHeight = 360.0;

/// 按主机平台和形态区分图标：Linux 或无头服务端显示服务器图标，其余显示 Mac 图标。
ReiconData computerIcon(SavedComputer computer) =>
    computer.isServer ? Reicons.server : Reicons.laptop;

/// 电脑列表副标题：无头/Linux 节点在地址前附简短标识，完整 Mac 只显示地址。
String computerSubtitle(
  AppLocalizations l,
  SavedComputer computer,
  String endpoint,
) {
  String tag = '';
  if (computer.platform == 'linux') {
    tag = l.homeHostLinux;
  } else if (computer.edition == 'headless') {
    tag = l.homeHostHeadless;
  }
  if (tag.isEmpty) return endpoint;
  if (endpoint.isEmpty) return tag;
  return l.homeHostSubtitleWithTag(tag, endpoint);
}

/// 配对码里的主地址（host:port），电脑列表的副标题；纯中转占位显示本地化「经外网中转」。
String computerEndpoint(SavedComputer computer, [AppLocalizations? l]) {
  try {
    final ep = PairingOffer.parse(computer.code).endpoint;
    if (isRelayPlaceholderEndpoint(ep)) {
      return l?.homeAddressRelay ?? '';
    }
    final uri = Uri.parse(ep);
    return uri.hasPort ? '${uri.host}:${uri.port}' : uri.host;
  } catch (_) {
    return '';
  }
}

/// 主动断开后首页的样子：列出配对过的电脑和台数，点一台就连它；底下可以扫码添加。
class _DisconnectedList extends StatelessWidget {
  const _DisconnectedList({required this.model, required this.onAdd});

  final PosseAppModel model;
  final VoidCallback onAdd;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final computers = model.computers;
    return ListView(
      padding: EdgeInsets.only(
        top: 8,
        bottom: 16 + MediaQuery.paddingOf(context).bottom,
      ),
      children: [
        Section(
          title: context.l10n.homeDisconnectedList(computers.length),
          inset: 50,
          children: [
            for (final computer in computers)
              RowTile(
                leading: ReiconView(
                  computerIcon(computer),
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(model.labelOf(computer, context.l10n)),
                subtitle: Text(
                  computerSubtitle(
                    context.l10n,
                    computer,
                    computerEndpoint(computer, context.l10n),
                  ),
                  style: mono(Fs.small, color: c.muted),
                ),
                onTap: () => model.connectCode(computer.code),
              ),
          ],
        ),
        Center(
          child: TextButton.icon(
            onPressed: onAdd,
            icon: const ReiconView(Reicons.qrScan, size: Ic.medium),
            label: Text(context.l10n.homeScanToAdd),
          ),
        ),
      ],
    );
  }
}

/// 工作区详情：改动、文件和历史三页。会话都在首页工作区下面，这里不再重复。
class TabScreen extends StatefulWidget {
  const TabScreen({
    super.key,
    required this.model,
    required this.worktree,
    this.page = 0,
  });

  final PosseAppModel model;
  final WorktreeRow worktree;

  /// 打开时停在哪一页：0 改动，1 文件，2 历史。
  final int page;

  @override
  State<TabScreen> createState() => _TabScreenState();
}

class _TabScreenState extends State<TabScreen> {
  late var _page = widget.page;

  /// 打开过的页。IndexedStack 会给每一页排版，没打开过的先放空盒，进页时只建看得见的那页。
  late final _seen = {widget.page};

  /// 工作区在列表里的最新一行，分支跟着首页的轮询变。
  WorktreeRow get _row {
    for (final row in widget.model.worktrees) {
      if (row.id == widget.worktree.id) return row;
    }
    return widget.worktree;
  }

  /// 分支在另一个工作区里检出着：换成那个工作区的改动页。
  void _openWorkspace(String id) {
    for (final w in widget.model.worktrees) {
      if (w.id != id) continue;
      Navigator.of(context).pushReplacement(
        MaterialPageRoute<void>(
          builder: (_) => TabScreen(model: widget.model, worktree: w),
        ),
      );
      return;
    }
  }

  Future<T> _git<T>(Future<T> Function(PhoneRpc rpc) run) {
    final rpc = widget.model.rpc;
    if (rpc == null) {
      return Future.error(const PhoneError(PhoneError.notConnected));
    }
    return run(rpc);
  }

  @override
  Widget build(BuildContext context) {
    final row = _row;
    final tabs = Segmented(
      labels: [
        context.l10n.workspaceTabChanges,
        context.l10n.workspaceTabFiles,
        context.l10n.workspaceTabHistory,
      ],
      selected: _page,
      onChanged: (i) => setState(() {
        _page = i;
        _seen.add(i);
      }),
    );
    // 分段放在顶栏里省一行；工作区名挪到改动页的分支卡上
    return Scaffold(
      appBar: AppBar(
        titleSpacing: 0,
        centerTitle: false,
        title: Padding(padding: const EdgeInsets.only(right: 16), child: tabs),
      ),
      body: SideSafe(
        child: Column(
          children: [
            // 顶栏里的分段上下各空 10，再空 2，和页面里别的块一样隔 12
            const SizedBox(height: 2),
            Expanded(
              child: IndexedStack(
                index: _page,
                children: [
                  if (!_seen.contains(0))
                    const SizedBox.shrink()
                  else
                    GitPane(
                      active: _page == 0,
                      title: worktreeLabel(row, context.l10n),
                      path: tildePath(row.path),
                      loadStatus: () =>
                          _git((rpc) => loadGitStatus(rpc, row.id)),
                      loadDiff: (file) =>
                          _git((rpc) => loadGitDiff(rpc, row.id, file)),
                      branches: GitBranchActions(
                        load: (repo) =>
                            _git((rpc) => loadGitBranches(rpc, row.id, repo)),
                        checkout: (repo, branch, force) => _git(
                          (rpc) => gitCheckout(
                            rpc,
                            row.id,
                            repo,
                            branch,
                            force: force,
                          ),
                        ),
                        workspaceName: (id) {
                          for (final w in widget.model.worktrees) {
                            if (w.id == id) {
                              return worktreeLabel(w, context.l10n);
                            }
                          }
                          return null;
                        },
                        openWorkspace: _openWorkspace,
                        onSwitched: () =>
                            unawaited(widget.model.refreshWorktrees()),
                      ),
                      onOpenFile: (path) => Navigator.of(context).push(
                        MaterialPageRoute<void>(
                          builder: (_) => FileViewer(
                            model: widget.model,
                            worktree: row.id,
                            path: path,
                          ),
                        ),
                      ),
                    ),
                  if (!_seen.contains(1))
                    const SizedBox.shrink()
                  else
                    FilesPane(
                      model: widget.model,
                      worktree: row.id,
                      active: _page == 1,
                    ),
                  if (!_seen.contains(2))
                    const SizedBox.shrink()
                  else
                    HistoryScreen(model: widget.model, cwd: row.path),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// 给电脑改名。输入框的控制器跟着对话框走：在外面关掉对话框后马上释放，
/// 关闭动画里的输入框还会用它，就报"used after being disposed"。
class _RenameDialog extends StatefulWidget {
  const _RenameDialog({required this.computer});

  final SavedComputer computer;

  @override
  State<_RenameDialog> createState() => _RenameDialogState();
}

class _RenameDialogState extends State<_RenameDialog> {
  late final _field = TextEditingController(text: widget.computer.customName);

  @override
  void dispose() {
    _field.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final computer = widget.computer;
    final l = context.l10n;
    return AlertDialog(
      title: Text(l.homeRenameTitle),
      content: SizedBox(
        width: double.maxFinite,
        child: TextField(
          controller: _field,
          autofocus: true,
          textInputAction: TextInputAction.done,
          onSubmitted: (v) => Navigator.pop(context, v),
          decoration: InputDecoration(
            hintText: computer.name.isEmpty ? l.homeRenameHint : computer.name,
            helperText: l.homeRenameHelper,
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

/// 「运行中」的排序：要你处理的在前，空闲在后，还没恢复的最后。
int runRank(AgentState state) => switch (state) {
  AgentState.waiting => 6,
  AgentState.unread => 5,
  AgentState.working || AgentState.tasks => 4,
  AgentState.background => 3,
  AgentState.starting => 2,
  AgentState.lost => 0,
  _ => 1,
};

/// 「运行中」的新顺序：prev 为空时整列按状态排（同状态照 natural 的先后）；否则去掉没了的会话，
/// 新出现的插到同状态那一段末尾，已有的不挪，状态变了只换图形，列表不跟着状态来回跳。
List<String> updateRunOrder(
  List<String>? prev,
  List<String> natural,
  int Function(String id) rank,
) {
  if (prev == null) {
    final out = List.of(natural);
    // List.sort 不保证稳定，按 natural 的下标兜底
    final at = {for (var i = 0; i < natural.length; i++) natural[i]: i};
    out.sort((x, y) {
      final d = rank(y) - rank(x);
      return d != 0 ? d : at[x]! - at[y]!;
    });
    return out;
  }
  final live = natural.toSet();
  final out = prev.where(live.contains).toList();
  final known = out.toSet();
  for (final id in natural) {
    if (known.contains(id)) continue;
    final r = rank(id);
    // 排在最后一个状态不比它低的后面：已有的降了档还留在前面，不能找「第一个比它低的」
    out.insert(out.lastIndexWhere((x) => rank(x) >= r) + 1, id);
  }
  return out;
}

/// 聚合到首页「机器人」子树下展示的运行中任务终端。
class _HomeBotTask {
  const _HomeBotTask({
    required this.tab,
    required this.displayTitle,
    required this.isSchedule,
    this.createdAt,
  });

  final SessionTab tab;
  final String displayTitle;
  final bool isSchedule;
  final DateTime? createdAt;
}
