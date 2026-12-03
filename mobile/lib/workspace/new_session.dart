import 'dart:async';

import 'package:flutter/foundation.dart' show listEquals;
import 'package:flutter/material.dart';

import '../app_state.dart';
import '../chat/transcript.dart' show chatWho;
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'agent_models.dart';
import 'models.dart';
import 'workspace.dart';

/// 打开新建会话的面板。[worktree] 为空且非 [forChat] 时先在面板里选工作区。
Future<void> showNewSession(
  BuildContext context,
  PosseAppModel model, {
  WorktreeRow? worktree,
  bool forChat = false,
}) {
  return showModalBottomSheet<void>(
    context: context,
    isScrollControlled: true,
    showDragHandle: true,
    useSafeArea: true,
    builder: (_) => _NewSessionSheet(
      model: model,
      worktree: worktree,
      forChat: forChat,
      host: context,
    ),
  );
}

class _NewSessionSheet extends StatefulWidget {
  const _NewSessionSheet({
    required this.model,
    required this.worktree,
    required this.forChat,
    required this.host,
  });

  final PosseAppModel model;
  final WorktreeRow? worktree;
  final bool forChat;

  /// 面板外面的页面：建好以后从这里打开会话。
  final BuildContext host;

  @override
  State<_NewSessionSheet> createState() => _NewSessionSheetState();
}

class _NewSessionSheetState extends State<_NewSessionSheet> {
  final _prompt = TextEditingController();
  late var _forChat =
      widget.forChat ||
      (widget.worktree != null && widget.worktree!.isChat) ||
      (widget.worktree == null &&
          widget.model.worktrees.isEmpty &&
          widget.model.supportsChat);
  late WorktreeRow? _worktree = widget.forChat
      ? widget.model.worktrees.where((w) => w.isChat).firstOrNull
      : widget.worktree ??
            (_forChat
                ? widget.model.worktrees.where((w) => w.isChat).firstOrNull
                : _defaultWorktree());

  List<String> _supportedAgents() =>
      widget.model.agents.where(isSupportedAgent).toList(growable: false);

  /// 选中的 agent，null 是普通终端；没点过时跟着电脑给的列表选第一个。
  late String? _agent = _supportedAgents().firstOrNull;
  var _picked = false;

  /// 上次画的 agent 列表：用于同步列表增删并及时重画模型目录、能力与偏好变化。
  late List<String> _shown = _supportedAgents();
  late PhoneRpc? _shownRpc = widget.model.rpc;
  late bool _supportsModels = widget.model.supportsModels;
  late bool _supportsChat = widget.model.supportsChat;
  AgentModelList? _shownCatalog;
  var _shownLoading = false;
  AgentLaunchPref _shownPref = const AgentLaunchPref();
  var _busy = false;
  String? _error;

  /// 没指定工作区时默认最近有动静的那个。
  WorktreeRow? _defaultWorktree() {
    final rows = List.of(widget.model.worktrees)
      ..sort((a, b) => b.lastActivityAt.compareTo(a.lastActivityAt));
    return rows.firstOrNull;
  }

  @override
  void initState() {
    super.initState();
    _syncShownModelState();
    widget.model.addListener(_modelChanged);
    unawaited(widget.model.refreshAgents());
    // 推迟到首帧后预取，避免在 build 阶段同步触发外部监听器的 setState。
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _prefetchSelectedAgentModels();
    });
  }

  void _syncShownModelState() {
    _supportsModels = widget.model.supportsModels;
    final ag = _agent;
    if (ag != null && canConfigureAgentModel(ag)) {
      _shownCatalog = widget.model.modelCatalog(ag);
      _shownLoading = widget.model.isLoadingModels(ag);
      _shownPref = widget.model.agentLaunchPref(ag);
    } else {
      _shownCatalog = null;
      _shownLoading = false;
      _shownPref = const AgentLaunchPref();
    }
  }

  void _prefetchSelectedAgentModels() {
    final ag = _agent;
    if (ag != null &&
        canConfigureAgentModel(ag) &&
        widget.model.supportsModels) {
      unawaited(widget.model.ensureAgentModels(ag));
    }
  }

  /// 监听电脑 agent 列表、工作区列表、连接切换、模型目录、能力与已保存偏好的变化；仅在相关数据变动时重画。
  void _modelChanged() {
    final agents = _supportedAgents();
    final agentsChanged = !listEquals(agents, _shown);
    final rpcChanged = !identical(widget.model.rpc, _shownRpc);
    var nextAgent = _agent;
    if (agentsChanged) {
      final keep = _picked && (_agent == null || agents.contains(_agent));
      if (!keep && !_busy) nextAgent = agents.firstOrNull;
    }
    var nextWorktree = _worktree;
    var nextForChat = _forChat;
    final rows = widget.model.worktrees;
    if (widget.forChat) {
      // 草稿入口始终跟踪当前草稿工作区，不锁死旧目录 ID。
      nextForChat = true;
      nextWorktree = rows.where((r) => r.isChat).firstOrNull;
    } else if (widget.worktree != null) {
      // 固定工作区模式：始终按原工作区 ID 在当前连接的最新工作区列表里重绑。
      // 切机/重连清空列表时先置空禁启，待新连接补回同 ID 工作区后自动恢复可启动。
      final fixedId = widget.worktree!.id;
      final matched = rows.where((r) => r.id == fixedId).firstOrNull;
      if (matched != null) {
        nextWorktree = matched;
        nextForChat = matched.isChat;
      } else if (rpcChanged || _worktree == null) {
        nextWorktree = null;
        nextForChat = false;
      }
    } else if (nextForChat) {
      final chatRow = rows.where((r) => r.isChat).firstOrNull;
      if (chatRow != null) {
        nextWorktree = chatRow;
      } else if (widget.model.supportsChat) {
        nextWorktree = null;
      } else {
        nextForChat = false;
        nextWorktree = _defaultWorktree();
      }
    } else {
      final matched = nextWorktree == null
          ? null
          : rows.where((r) => r.id == nextWorktree!.id).firstOrNull;
      if (matched != null) {
        nextWorktree = matched;
        nextForChat = matched.isChat;
      } else {
        nextWorktree = _defaultWorktree();
        nextForChat =
            nextWorktree == null &&
            rows.isEmpty &&
            widget.model.supportsChat;
      }
    }
    final nextSupport = widget.model.supportsModels;
    final nextChatSupport = widget.model.supportsChat;
    final cfg = nextAgent != null && canConfigureAgentModel(nextAgent);
    final nextCatalog = cfg ? widget.model.modelCatalog(nextAgent) : null;
    final nextLoading = cfg ? widget.model.isLoadingModels(nextAgent) : false;
    final nextPref = cfg
        ? widget.model.agentLaunchPref(nextAgent)
        : const AgentLaunchPref();

    if (!agentsChanged &&
        !rpcChanged &&
        nextWorktree?.id == _worktree?.id &&
        nextForChat == _forChat &&
        nextChatSupport == _supportsChat &&
        nextAgent == _agent &&
        nextSupport == _supportsModels &&
        identical(nextCatalog, _shownCatalog) &&
        nextLoading == _shownLoading &&
        nextPref == _shownPref) {
      return;
    }
    final switchedAgent = nextAgent != _agent;
    setState(() {
      _shown = agents;
      _shownRpc = widget.model.rpc;
      _worktree = nextWorktree;
      _forChat = nextForChat;
      _supportsChat = nextChatSupport;
      _agent = nextAgent;
      _supportsModels = nextSupport;
      _shownCatalog = nextCatalog;
      _shownLoading = nextLoading;
      _shownPref = nextPref;
    });
    if (switchedAgent || rpcChanged || (!agentsChanged && nextSupport)) {
      _prefetchSelectedAgentModels();
    }
  }

  @override
  void dispose() {
    widget.model.removeListener(_modelChanged);
    _prompt.dispose();
    super.dispose();
  }

  Future<void> _pickWorktree() async {
    if (_busy) return;
    FocusManager.instance.primaryFocus?.unfocus();
    final openedRpc = widget.model.rpc;
    final picked = await showWorkspacePicker(
      context,
      widget.model.worktrees,
      selected: _forChat && _worktree == null
          ? virtualChatWorktreeId
          : _worktree?.id,
      includeVirtualChat: widget.model.supportsChat,
    );
    if (picked == null || !mounted) return;
    // 切换电脑后丢弃旧选择器回来的过期工作区，仅接受仍属于当前连接列表的工作区。
    if (!identical(widget.model.rpc, openedRpc)) return;
    if (picked.id == virtualChatWorktreeId) {
      if (!widget.model.supportsChat) return;
      final existing = widget.model.worktrees.where((r) => r.isChat).firstOrNull;
      setState(() {
        _forChat = true;
        _worktree = existing;
      });
      return;
    }
    final current = widget.model.worktrees
        .where((r) => r.id == picked.id)
        .firstOrNull;
    if (current != null) {
      setState(() {
        _forChat = current.isChat;
        _worktree = current;
      });
    }
  }

  void _savePref(
    String ag,
    AgentLaunchPref next,
    AgentModelList catalog,
    AgentModelOption? targetOpt, {
    PhoneRpc? expectedRpc,
  }) {
    // 防止切机通知到达后、面板下一帧重绘前，点击旧连接的芯片把来源电脑的变体盖章成新电脑偏好。
    if (expectedRpc != null &&
        (!identical(widget.model.rpc, expectedRpc) ||
            !widget.model.supportsModels)) {
      return;
    }
    final norm = normalizeAgentName(ag);
    var toSave = next;
    // 对 Cursor 聚合模型同时落盘真实变体 ID 与 modelGroup：
    // 同机冷启动直传真实变体 ID，跨机目录返回后按 modelGroup 在目标主机变体集合里重新适配。
    if (norm == 'cursor' &&
        targetOpt != null &&
        targetOpt.variants.isNotEmpty &&
        (toSave.model.trim().isNotEmpty ||
            toSave.effort.trim().isNotEmpty ||
            toSave.fast != null)) {
      final resolved = resolveLaunchModel(
        norm,
        catalog,
        targetOpt.id,
        toSave.effort,
        toSave.fast,
        modelGroup: targetOpt.id,
      );
      if (resolved.model.isNotEmpty) {
        toSave = toSave.copyWith(
          model: resolved.model,
          modelGroup: targetOpt.id,
          modelLabel: targetOpt.label,
        );
      }
    }
    widget.model.setAgentLaunchPref(norm, toSave);
  }

  Future<void> _pickModel(String ag) async {
    if (_busy) return;
    // 拉起嵌套底部面板前先收起软键盘焦点，遵循 docs/mobile-design.md。
    FocusManager.instance.primaryFocus?.unfocus();
    final openedRpc = widget.model.rpc;
    if (openedRpc == null || !widget.model.supportsModels) return;
    unawaited(widget.model.ensureAgentModels(ag));
    await showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      showDragHandle: true,
      useSafeArea: true,
      builder: (_) => _ModelPickerSheet(
        model: widget.model,
        agent: ag,
        boundRpc: openedRpc,
        onSelect: (next, catalog, targetOpt) {
          if (!identical(widget.model.rpc, openedRpc) ||
              !widget.model.supportsModels) {
            return;
          }
          _savePref(ag, next, catalog, targetOpt);
        },
      ),
    );
  }

  Future<void> _start() async {
    final startRpc = widget.model.rpc;
    var row = _worktree;
    // 重连后主机能力尚未返回时，草稿模式不能跳过服务端核对而直接使用缓存工作区。
    if (_forChat && widget.model.hostStatus == null) return;
    final verifyChat = _forChat && widget.model.supportsChat;
    // 防同一帧重绘前连续双击重复发出多次 createTerminal。
    if (_busy || startRpc == null || (row == null && !verifyChat)) return;
    final draftName = context.l10n.homeDrafts;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      if (verifyChat) {
        // 始终向服务端核对当下草稿工作区，避免打开面板期间电脑改过草稿目录而落到旧目录。
        row = await widget.model.ensureChatWorktree(
          draftName,
          expectedRpc: startRpc,
          verifyServer: true,
        );
        if (!mounted || row == null || !identical(widget.model.rpc, startRpc)) {
          if (mounted) setState(() => _busy = false);
          return;
        }
        _worktree = row;
      }
      if (row == null) return;
      final prompt = _prompt.text.trim();
      final params = <String, Object?>{
        'worktree': row.id,
        if (_forChat) 'requireChat': true,
        'agent': ?_agent,
        if (_agent != null && prompt.isNotEmpty) 'agentPrompt': prompt,
      };
      if (_agent != null &&
          canConfigureAgentModel(_agent) &&
          widget.model.supportsModels) {
        final norm = normalizeAgentName(_agent);
        final pref = widget.model.agentLaunchPref(norm);
        final catalog =
            widget.model.modelCatalog(norm) ?? AgentModelList(agent: norm);
        final caps = effectiveLaunchCapabilities(norm, catalog, pref);
        // 先按当前主机目录校验档位有效性，再进解析器（防止跨机残留的 Cursor 旧档位回退到未选变体）。
        final validEffort =
            caps.effectiveEffort.isNotEmpty &&
                caps.efforts.contains(caps.effectiveEffort)
            ? caps.effectiveEffort
            : '';
        // 显式关闭（false）始终安全透传以覆盖主机默认开启；开启（true）仅在当前目录确认支持时发送。
        final effectiveFast = pref.fast == false
            ? false
            : (caps.supportsFast ? pref.fast : null);
        final resolved =
            norm == 'cursor' &&
                displayModels(catalog).isEmpty &&
                pref.modelGroup.isNotEmpty &&
                widget.model.isLaunchPrefFromDifferentHost(norm)
            // 已切到另一台电脑且其 Cursor 目录尚未返回时，不把来源电脑的旧变体（含 *-fast）盲发过去。
            ? (model: '', effort: '', fast: null)
            : resolveLaunchModel(
                norm,
                catalog,
                pref.model,
                validEffort,
                effectiveFast,
                modelGroup: pref.modelGroup,
              );
        if (resolved.model.isNotEmpty) params['model'] = resolved.model;
        if (resolved.effort.isNotEmpty &&
            caps.efforts.contains(resolved.effort)) {
          params['effort'] = resolved.effort;
        }
        if (resolved.fast != null &&
            (resolved.fast == false || caps.supportsFast)) {
          params['fast'] = resolved.fast;
        }
      }
      final res = await startRpc.call('session.tabs.createTerminal', params);
      if (!mounted || !identical(widget.model.rpc, startRpc)) {
        if (mounted) setState(() => _busy = false);
        return;
      }
      final tab = res['tab'];
      final terminal = tab is Map ? tab['terminal'] as String? : null;
      if (terminal == null) throw const PhoneError(PhoneError.noNewTerminal);
      final opened = await _waitForTab(startRpc, row.id, terminal);
      if (!mounted ||
          opened == null ||
          !identical(widget.model.rpc, startRpc)) {
        if (mounted) setState(() => _busy = false);
        return;
      }
      final route = ModalRoute.of(context);
      if (route != null && route.isCurrent) {
        Navigator.of(context).pop();
      } else if (route != null && route.isActive) {
        Navigator.of(context).removeRoute(route);
      }
      if (widget.host.mounted) openSession(widget.host, widget.model, opened);
    } catch (error) {
      if (mounted) {
        setState(() {
          _busy = false;
          if (identical(widget.model.rpc, startRpc)) {
            _error = friendlyError(error, context.l10n);
          }
        });
      }
    }
  }

  /// 会话编号可能晚于启动结果，最久等 4 秒；严格绑定发起时的 [startRpc]，切机或断线立即中止不查新连接。
  Future<SessionTab?> _waitForTab(
    PhoneRpc startRpc,
    String worktree,
    String terminal,
  ) async {
    final fallback = SessionTab(
      worktreeId: worktree,
      title: _agent ?? 'shell',
      terminalId: terminal,
      agent: _agent,
    );
    if (_agent == null) return fallback;
    final deadline = DateTime.now().add(const Duration(seconds: 4));
    var latest = fallback;
    while (DateTime.now().isBefore(deadline)) {
      if (!mounted || !identical(widget.model.rpc, startRpc)) return null;
      try {
        final res = await startRpc.call('session.tabs.list', {
          'worktree': worktree,
        });
        if (!mounted || !identical(widget.model.rpc, startRpc)) return null;
        for (final tab in parseTabs(worktree, res['tabs'])) {
          if (tab.terminalId != terminal) continue;
          latest = tab;
          if (tab.eligible) return tab;
        }
      } catch (_) {}
      await Future<void>.delayed(const Duration(milliseconds: 500));
    }
    if (!mounted || !identical(widget.model.rpc, startRpc)) return null;
    unawaited(widget.model.refreshWorktrees());
    return latest;
  }

  String _modelSubtitle(
    AppLocalizations l,
    AgentModelList catalog,
    AgentLaunchPref pref,
  ) {
    final id = pref.model.trim();
    final groupId = pref.modelGroup.trim();
    if (id.isNotEmpty) {
      final opt =
          findDisplayModel(catalog, id) ??
          (groupId.isNotEmpty ? findDisplayModel(catalog, groupId) : null);
      if (opt != null && opt.label.isNotEmpty) return opt.label;
      // 跨机 Cursor 目录已加载但整组不存在，或刚切到另一台电脑且目录尚未返回时，与启动回退一致展示目标默认模型。
      final crossHostPendingCursor =
          normalizeAgentName(catalog.agent) == 'cursor' &&
          displayModels(catalog).isEmpty &&
          groupId.isNotEmpty &&
          widget.model.isLaunchPrefFromDifferentHost('cursor');
      final missingCursorGroup =
          normalizeAgentName(catalog.agent) == 'cursor' &&
          displayModels(catalog).isNotEmpty &&
          groupId.isNotEmpty;
      if (!missingCursorGroup && !crossHostPendingCursor) {
        if (pref.modelLabel.trim().isNotEmpty) return pref.modelLabel.trim();
        return id;
      }
    }
    if (catalog.defaultModel.isNotEmpty) {
      final defOpt = findDisplayModel(catalog, catalog.defaultModel);
      final label = (defOpt != null && defOpt.label.isNotEmpty)
          ? defOpt.label
          : catalog.defaultModel;
      return l.sessionModelDefaultWith(label);
    }
    return l.sessionModelDefault;
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final row = _worktree;
    final virtualChat = row == null && _forChat && _supportsChat;
    final isChatTarget = (row?.isChat ?? false) || virtualChat;
    final chatHostReady = !_forChat || widget.model.hostStatus != null;
    final canStart =
        !_busy &&
        chatHostReady &&
        (row != null || virtualChat) &&
        widget.model.rpc != null;
    final keyboard = MediaQuery.viewInsetsOf(context).bottom;
    final safeBottom = keyboard > 0
        ? 0.0
        : MediaQuery.paddingOf(context).bottom;
    final ag = _agent;
    final showModelSection =
        ag != null && canConfigureAgentModel(ag) && _supportsModels;

    return Padding(
      padding: EdgeInsets.only(bottom: keyboard),
      child: SingleChildScrollView(
        padding: EdgeInsets.only(bottom: safeBottom),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(20, 0, 20, 14),
              child: Text(
                l.sessionNew,
                style: TextStyle(
                  fontSize: Fs.title,
                  fontWeight: Fw.bold,
                  color: c.text,
                ),
              ),
            ),
            Section(
              title: l.sessionWorkspace,
              inset: 48,
              children: [
                RowTile(
                  leading: ReiconView(
                    isChatTarget ? Reicons.edit : Reicons.folder,
                    size: Ic.button,
                    color: c.accent,
                  ),
                  title: Text(
                    virtualChat
                        ? l.homeDrafts
                        : row == null
                        ? l.sessionNoWorkspaces
                        : worktreeLabel(row, l),
                  ),
                  subtitle: row == null || row.isChat
                      ? null
                      : Text(
                          row.branch.isNotEmpty
                              ? row.branch
                              : tildePath(row.path),
                          style: mono(Fs.small, color: c.muted),
                        ),
                  // 从工作区详情页或置顶草稿 + 进来时工作区已经定了；启动进行中禁止再拉起选择器
                  onTap: widget.worktree == null && !widget.forChat && !_busy
                      ? _pickWorktree
                      : null,
                ),
              ],
            ),
            Padding(
              padding: const EdgeInsets.fromLTRB(20, 0, 20, 8),
              child: Text(
                l.sessionOpenWith,
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                  color: c.muted,
                ),
              ),
            ),
            SingleChildScrollView(
              scrollDirection: Axis.horizontal,
              padding: const EdgeInsets.fromLTRB(12, 0, 12, 16),
              child: Row(
                children: [
                  for (final agent in <String?>[..._shown, null])
                    _agentChoice(c, agent),
                ],
              ),
            ),
            if (showModelSection) _buildModelConfig(context, c, l, ag),
            if (ag != null)
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
                child: TextField(
                  controller: _prompt,
                  minLines: 2,
                  maxLines: 6,
                  decoration: InputDecoration(
                    hintText: l.sessionPromptHint,
                    fillColor: c.card,
                  ),
                ),
              ),
            if (_error != null) NoticeBar(_error!),
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 4, 16, 16),
              child: FilledButton(
                onPressed: canStart ? _start : null,
                child: Text(
                  _busy
                      ? l.sessionStarting
                      : ag == null
                      ? l.sessionOpenTerminal
                      : l.sessionStartChat(chatWho(l, 'assistant', ag)),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  Widget _buildModelConfig(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
    String ag,
  ) {
    final norm = normalizeAgentName(ag);
    final buildRpc = _shownRpc;
    final catalog = _shownCatalog ?? AgentModelList(agent: norm);
    final pref = _shownPref;
    final caps = effectiveLaunchCapabilities(norm, catalog, pref);
    final capOpt = caps.capabilityOption;
    final efforts = caps.efforts;
    final canFast = caps.supportsFast;
    final fastOn = pref.fast ?? caps.defaultFast;
    final activeEffort = caps.effectiveEffort;

    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Section(
          inset: 48,
          children: [
            RowTile(
              leading: ReiconView(
                Reicons.sparkle,
                size: Ic.button,
                color: c.accent,
              ),
              title: Text(l.sessionModel),
              subtitle: Text(_modelSubtitle(l, catalog, pref)),
              trailing: _shownLoading && displayModels(catalog).isEmpty
                  ? const SizedBox(
                      width: 16,
                      height: 16,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : null,
              onTap: _busy ? null : () => _pickModel(ag),
            ),
          ],
        ),
        if (efforts.isNotEmpty || canFast || !pref.isEmpty)
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                if (efforts.isNotEmpty || canFast)
                  Row(
                    children: [
                      if (efforts.isNotEmpty)
                        Text(
                          l.sessionEffort,
                          style: TextStyle(
                            fontSize: Fs.small,
                            fontWeight: Fw.medium,
                            color: c.muted,
                          ),
                        ),
                      const Spacer(),
                      if (canFast)
                        _configChip(
                          c,
                          label: l.sessionFast,
                          selected: fastOn,
                          icon: Reicons.bolt,
                          onTap: _busy
                              ? null
                              : () {
                                  // 使用 caps.effectiveEffort：保留默认档位高亮（空串），同时保留手输非默认平铺变体的真实档位。
                                  final next = pref.copyWith(
                                    effort: caps.effectiveEffort,
                                    fast: !fastOn,
                                  );
                                  _savePref(
                                    ag,
                                    next,
                                    catalog,
                                    capOpt,
                                    expectedRpc: buildRpc,
                                  );
                                },
                        ),
                    ],
                  ),
                if (efforts.isNotEmpty) ...[
                  const SizedBox(height: 8),
                  Wrap(
                    spacing: 6,
                    runSpacing: 6,
                    children: [
                      _configChip(
                        c,
                        label: l.sessionModelDefault,
                        selected: activeEffort.isEmpty,
                        onTap: _busy
                            ? null
                            : () {
                                final next = pref.copyWith(
                                  effort: '',
                                  fast: _retainedFastOverride(
                                    norm,
                                    catalog,
                                    capOpt,
                                    '',
                                    pref.fast,
                                  ),
                                );
                                _savePref(
                                  ag,
                                  next,
                                  catalog,
                                  capOpt,
                                  expectedRpc: buildRpc,
                                );
                              },
                      ),
                      for (final ef in efforts)
                        _configChip(
                          c,
                          label: _effortLabel(l, ef),
                          selected: activeEffort.toLowerCase() == ef,
                          onTap: _busy
                              ? null
                              : () {
                                  final next = pref.copyWith(
                                    effort: ef,
                                    fast: _retainedFastOverride(
                                      norm,
                                      catalog,
                                      capOpt,
                                      ef,
                                      pref.fast,
                                    ),
                                  );
                                  _savePref(
                                    ag,
                                    next,
                                    catalog,
                                    capOpt,
                                    expectedRpc: buildRpc,
                                  );
                                },
                        ),
                    ],
                  ),
                ],
                if (!pref.isEmpty) ...[
                  const SizedBox(height: 6),
                  Align(
                    alignment: Alignment.centerRight,
                    child: TextButton(
                      onPressed: _busy
                          ? null
                          : () {
                              if (buildRpc != null &&
                                  (!identical(widget.model.rpc, buildRpc) ||
                                      !widget.model.supportsModels)) {
                                return;
                              }
                              widget.model.setAgentLaunchPref(
                                norm,
                                const AgentLaunchPref(),
                              );
                            },
                      child: Text(
                        l.commonResetToDefault,
                        style: TextStyle(fontSize: Fs.small, color: c.muted),
                      ),
                    ),
                  ),
                ],
              ],
            ),
          ),
      ],
    );
  }

  Widget _configChip(
    PosseColors c, {
    required String label,
    required bool selected,
    ReiconData? icon,
    required VoidCallback? onTap,
  }) {
    final fg = selected ? c.accent : c.muted;
    return GestureDetector(
      behavior: HitTestBehavior.opaque,
      onTap: onTap,
      child: AnimatedContainer(
        duration: const Duration(milliseconds: 120),
        padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
        decoration: BoxDecoration(
          color: selected ? c.tint : c.card,
          borderRadius: BorderRadius.circular(Rd.button),
          border: Border.all(
            color: selected ? c.accent : Colors.transparent,
            width: 1,
          ),
        ),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            if (icon != null) ...[
              ReiconView(icon, size: Ic.inline, color: fg),
              const SizedBox(width: 4),
            ],
            Text(
              label,
              style: TextStyle(
                fontSize: Fs.small,
                fontWeight: selected ? Fw.medium : Fw.body,
                color: fg,
              ),
            ),
          ],
        ),
      ),
    );
  }

  Widget _agentChoice(PosseColors c, String? agent) {
    final selected = agent == _agent;
    return GestureDetector(
      behavior: HitTestBehavior.opaque,
      onTap: _busy
          ? null
          : () {
              if (_agent == agent) return;
              setState(() {
                _agent = agent;
                _picked = true;
                _syncShownModelState();
              });
              _prefetchSelectedAgentModels();
            },
      child: ConstrainedBox(
        constraints: const BoxConstraints(minWidth: 76),
        child: AnimatedContainer(
          duration: const Duration(milliseconds: 150),
          margin: const EdgeInsets.symmetric(horizontal: 4),
          padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 10),
          decoration: BoxDecoration(
            color: selected ? c.tint : c.card,
            borderRadius: BorderRadius.circular(Rd.input),
            border: Border.all(
              color: selected ? c.accent : Colors.transparent,
              width: 1.5,
            ),
          ),
          child: Column(
            children: [
              AgentTile(agent: agent, size: Ic.large),
              const SizedBox(height: 6),
              Text(
                agent == null
                    ? context.l10n.sessionTerminal
                    : chatWho(context.l10n, 'assistant', agent),
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                  color: selected ? c.accent : c.text,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// 在切换模型或思考深度时决定是否保留已有快速模式覆写（与桌面端 retainedFastOverride 对齐）：
/// 目录确认支持时原样保留；不支持或快速能力未知时，仅对 Claude/Codex 保留显式关闭（false），其余裁为 null。
bool? _retainedFastOverride(
  String norm,
  AgentModelList catalog,
  AgentModelOption? opt,
  String effort,
  bool? currentFast,
) {
  if (currentFast == null) return null;
  if (optionSupportsFast(catalog, opt, effort)) return currentFast;
  if (currentFast == false && (norm == 'claude' || norm == 'codex')) {
    return false;
  }
  return null;
}

class _ModelPickerSheet extends StatefulWidget {
  const _ModelPickerSheet({
    required this.model,
    required this.agent,
    required this.boundRpc,
    required this.onSelect,
  });

  final PosseAppModel model;
  final String agent;
  final PhoneRpc boundRpc;
  final void Function(
    AgentLaunchPref next,
    AgentModelList catalog,
    AgentModelOption? targetOpt,
  )
  onSelect;

  @override
  State<_ModelPickerSheet> createState() => _ModelPickerSheetState();
}

class _ModelPickerSheetState extends State<_ModelPickerSheet> {
  final _search = TextEditingController();
  var _query = '';
  var _dismissed = false;

  @override
  void initState() {
    super.initState();
    widget.model.addListener(_onModelChange);
    _search.addListener(() {
      final q = _search.text;
      if (q != _query) setState(() => _query = q);
    });
    // 若在推入后、首帧挂载前连接已断开或切走，首帧后立即安全收起自身路由。
    if (!_stillValid) {
      WidgetsBinding.instance.addPostFrameCallback((_) => _dismissSelf());
    }
  }

  /// 仅收起当前选择器自身的路由，绝不因退出动画期间的二次通知误关下层新建会话面板。
  void _dismissSelf() {
    if (_dismissed || !mounted) return;
    _dismissed = true;
    final route = ModalRoute.of(context);
    if (route == null) return;
    if (route.isCurrent) {
      Navigator.of(context).pop();
    } else if (route.isActive) {
      Navigator.of(context).removeRoute(route);
    }
  }

  bool get _stillValid =>
      !_dismissed &&
      mounted &&
      widget.model.supportsModels &&
      identical(widget.model.rpc, widget.boundRpc);

  void _onModelChange() {
    if (!mounted) return;
    if (!_stillValid) {
      _dismissSelf();
      return;
    }
    setState(() {});
  }

  @override
  void dispose() {
    widget.model.removeListener(_onModelChange);
    _search.dispose();
    super.dispose();
  }

  void _chooseDefault(AgentModelList catalog, AgentLaunchPref pref) {
    if (!_stillValid) {
      _dismissSelf();
      return;
    }
    final norm = normalizeAgentName(widget.agent);
    final defOpt = catalog.defaultModel.isNotEmpty
        ? findDisplayModel(catalog, catalog.defaultModel)
        : null;
    String nextEffort = pref.effort;
    bool? nextFast = pref.fast;
    if (norm == 'cursor') {
      nextEffort = '';
      nextFast = null;
    } else {
      final defEfforts = defOpt != null
          ? defOpt.efforts
          : (catalog.efforts.isNotEmpty
                ? catalog.efforts
                : defaultEffortsFor(norm));
      if (nextEffort.isNotEmpty &&
          (defEfforts.isEmpty || !defEfforts.contains(nextEffort))) {
        nextEffort = '';
      }
      nextFast = _retainedFastOverride(
        norm,
        catalog,
        defOpt,
        nextEffort,
        nextFast,
      );
    }
    widget.onSelect(
      AgentLaunchPref(effort: nextEffort, fast: nextFast),
      catalog,
      null,
    );
    _dismissSelf();
  }

  void _chooseOption(
    AgentModelList catalog,
    AgentLaunchPref pref,
    AgentModelOption opt,
  ) {
    if (!_stillValid) {
      _dismissSelf();
      return;
    }
    final norm = normalizeAgentName(widget.agent);
    var nextEffort = pref.effort;
    if (opt.efforts.isEmpty ||
        (nextEffort.isNotEmpty && !opt.efforts.contains(nextEffort))) {
      nextEffort = '';
    }
    widget.onSelect(
      AgentLaunchPref(
        model: opt.id,
        modelLabel: opt.label,
        effort: nextEffort,
        fast: _retainedFastOverride(norm, catalog, opt, nextEffort, pref.fast),
      ),
      catalog,
      opt,
    );
    _dismissSelf();
  }

  void _chooseCustom(
    AgentModelList catalog,
    AgentLaunchPref pref,
    String customId,
  ) {
    if (!_stillValid) {
      _dismissSelf();
      return;
    }
    final norm = normalizeAgentName(widget.agent);
    if (norm == 'cursor') {
      // 若手输的是已知 Cursor 真实变体 ID（如 gpt-5.4-low / gpt-5.4-extra-high），
      // 直接保留精确 variant.id（传 targetOpt=null，不被同档位其他变体覆写）。
      final matchedOpt = findDisplayModel(catalog, customId);
      final variant = findModelVariant(matchedOpt, customId);
      if (matchedOpt != null && variant != null) {
        widget.onSelect(
          AgentLaunchPref(
            model: variant.id,
            modelGroup: matchedOpt.id,
            modelLabel: matchedOpt.label,
            effort: variant.effort,
            fast: variant.fast ? true : null,
          ),
          catalog,
          null,
        );
        _dismissSelf();
        return;
      }
    }
    widget.onSelect(
      AgentLaunchPref(
        model: customId,
        modelLabel: customId,
        effort: norm == 'cursor' ? '' : pref.effort,
        fast: norm == 'cursor' ? null : pref.fast,
      ),
      catalog,
      null,
    );
    _dismissSelf();
  }

  @override
  Widget build(BuildContext context) {
    if (!_stillValid) {
      WidgetsBinding.instance.addPostFrameCallback((_) => _dismissSelf());
      return const SizedBox.shrink();
    }
    final c = PosseColors.of(context);
    final l = context.l10n;
    final norm = normalizeAgentName(widget.agent);
    final catalog =
        widget.model.modelCatalog(norm) ?? AgentModelList(agent: norm);
    final loading = widget.model.isLoadingModels(norm);
    final pref = widget.model.agentLaunchPref(norm);
    final models = displayModels(catalog);
    final selOpt = findDisplayModel(catalog, pref.model);
    final selId = selOpt?.id ?? pref.model.trim();

    final query = _query.trim();
    final lowQ = query.toLowerCase();
    var exactMatch = false;
    final filtered = <AgentModelOption>[];
    for (final opt in models) {
      if (lowQ.isEmpty ||
          opt.label.toLowerCase().contains(lowQ) ||
          opt.id.toLowerCase().contains(lowQ) ||
          opt.aliases.any((a) => a.toLowerCase().contains(lowQ))) {
        filtered.add(opt);
      }
      if (lowQ.isNotEmpty &&
          (optionMatchesId(opt, query) || opt.label.toLowerCase() == lowQ)) {
        exactMatch = true;
      }
    }

    var defaultLabel = l.sessionModelDefault;
    if (catalog.defaultModel.isNotEmpty) {
      final defOpt = findDisplayModel(catalog, catalog.defaultModel);
      final name = (defOpt != null && defOpt.label.isNotEmpty)
          ? defOpt.label
          : catalog.defaultModel;
      defaultLabel = l.sessionModelDefaultWith(name);
    }

    final keyboard = MediaQuery.viewInsetsOf(context).bottom;
    final safeBottom = keyboard > 0
        ? 0.0
        : MediaQuery.paddingOf(context).bottom;
    final agentTitle = chatWho(l, 'assistant', widget.agent);

    return Padding(
      padding: EdgeInsets.only(bottom: keyboard),
      child: ConstrainedBox(
        constraints: BoxConstraints(
          maxHeight: MediaQuery.sizeOf(context).height * 0.72,
        ),
        // 横屏软键盘挤压时整体随 CustomScrollView 滚动，彻底消除标题与搜索栏固定占高引发的 RenderFlex 溢出。
        child: CustomScrollView(
          shrinkWrap: true,
          slivers: [
            SliverToBoxAdapter(
              child: Padding(
                padding: const EdgeInsets.fromLTRB(20, 0, 12, 8),
                child: Row(
                  children: [
                    Expanded(
                      child: Text(
                        l.sessionPickModel(agentTitle),
                        style: TextStyle(
                          fontSize: Fs.title,
                          fontWeight: Fw.bold,
                          color: c.text,
                        ),
                      ),
                    ),
                    if (loading)
                      const Padding(
                        padding: EdgeInsets.all(12),
                        child: SizedBox(
                          width: 16,
                          height: 16,
                          child: CircularProgressIndicator(strokeWidth: 2),
                        ),
                      )
                    else
                      IconButton(
                        tooltip: l.commonRefresh,
                        onPressed: () => unawaited(
                          widget.model.ensureAgentModels(norm, refresh: true),
                        ),
                        icon: ReiconView(
                          Reicons.refresh,
                          size: Ic.small,
                          color: c.muted,
                        ),
                      ),
                  ],
                ),
              ),
            ),
            SliverToBoxAdapter(
              child: Padding(
                padding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
                child: TextField(
                  controller: _search,
                  textInputAction: TextInputAction.done,
                  onSubmitted: (raw) {
                    final q = raw.trim();
                    if (q.isEmpty) return;
                    for (final opt in filtered) {
                      if (optionMatchesId(opt, q) ||
                          opt.label.toLowerCase() == q.toLowerCase()) {
                        _chooseOption(catalog, pref, opt);
                        return;
                      }
                    }
                    if (filtered.isNotEmpty) {
                      _chooseOption(catalog, pref, filtered.first);
                    } else {
                      _chooseCustom(catalog, pref, q);
                    }
                  },
                  decoration: InputDecoration(
                    hintText: l.sessionSearchModels,
                    fillColor: c.card,
                    suffixIcon: query.isEmpty
                        ? null
                        : IconButton(
                            onPressed: _search.clear,
                            icon: ReiconView(
                              Reicons.close,
                              size: Ic.small,
                              color: c.faint,
                            ),
                          ),
                  ),
                ),
              ),
            ),
            SliverPadding(
              padding: EdgeInsets.only(bottom: safeBottom),
              sliver: SliverList(
                delegate: SliverChildListDelegate([
                  Section(
                    children: [
                      if (lowQ.isEmpty)
                        RowTile(
                          chevron: false,
                          title: Text(defaultLabel),
                          trailing: selId.isEmpty
                              ? ReiconView(Reicons.check, color: c.accent)
                              : null,
                          onTap: () => _chooseDefault(catalog, pref),
                        ),
                      for (final opt in filtered)
                        RowTile(
                          chevron: false,
                          title: Text(opt.label),
                          subtitle: opt.id != opt.label
                              ? Text(
                                  opt.id,
                                  style: mono(Fs.small, color: c.muted),
                                )
                              : null,
                          trailing:
                              selId.isNotEmpty &&
                                  selId.toLowerCase() == opt.id.toLowerCase()
                              ? ReiconView(Reicons.check, color: c.accent)
                              : null,
                          onTap: () => _chooseOption(catalog, pref, opt),
                        ),
                      if (query.isNotEmpty && !exactMatch)
                        RowTile(
                          chevron: false,
                          title: Text(l.sessionUseCustomModel(query)),
                          trailing: pref.model.trim().toLowerCase() == lowQ
                              ? ReiconView(Reicons.check, color: c.accent)
                              : null,
                          onTap: () => _chooseCustom(catalog, pref, query),
                        ),
                    ],
                  ),
                  if (catalog.error.isNotEmpty && models.isEmpty)
                    Padding(
                      padding: const EdgeInsets.symmetric(
                        horizontal: 16,
                        vertical: 8,
                      ),
                      child: Row(
                        children: [
                          Expanded(
                            child: Text(
                              l.sessionLoadModelsError,
                              style: TextStyle(
                                fontSize: Fs.small,
                                color: c.muted,
                              ),
                            ),
                          ),
                          TextButton(
                            onPressed: () => unawaited(
                              widget.model.ensureAgentModels(
                                norm,
                                refresh: true,
                              ),
                            ),
                            child: Text(l.commonRetry),
                          ),
                        ],
                      ),
                    ),
                ]),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

String _effortLabel(AppLocalizations l, String effort) {
  switch (effort.trim().toLowerCase()) {
    case 'none':
      return l.sessionEffortNone;
    case 'minimal':
      return l.sessionEffortMinimal;
    case 'low':
      return l.sessionEffortLow;
    case 'medium':
      return l.sessionEffortMedium;
    case 'high':
      return l.sessionEffortHigh;
    case 'xhigh':
      return l.sessionEffortXHigh;
    case 'max':
      return l.sessionEffortMax;
    case 'ultra':
      return l.sessionEffortUltra;
    default:
      return effort;
  }
}
