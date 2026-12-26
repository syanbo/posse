import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../app_state.dart';
import '../chat/battery_label.dart';
import '../chat/latency_label.dart';
import '../chat/transcript.dart' show chatWho;
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/file_icons.dart';
import '../ui/loading.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../workspace/models.dart';
import '../workspace/session_actions.dart' show closeSessionSubtitle;
import '../workspace/workspace.dart' show openSession;

const _autoRefreshInterval = Duration(seconds: 10);
// 对齐终端行标题起点：行左内边距 14 + 展开箭头 + 6 + AgentTile + 10。
const _termRowDividerInset = 14.0 + Ic.small + 6.0 + Ic.medium + 10.0;

/// 手机端「主机详情」数据模型：对应服务端 posse.host.info / posse.host.memory。
class HostDetailsData {
  const HostDetailsData({
    required this.version,
    required this.commit,
    required this.build,
    required this.platform,
    required this.arch,
    required this.edition,
    required this.managed,
    required this.pid,
    required this.startedAtMs,
    required this.home,
    required this.terminals,
    required this.runningTerminals,
    required this.daemonMemoryKB,
    this.battery,
  });

  final String version;
  final String commit;
  final String build;
  final String platform;
  final String arch;
  final String edition;
  final bool managed;
  final int pid;
  final int startedAtMs;
  final String home;
  final int terminals;
  final int runningTerminals;
  final int daemonMemoryKB;
  final HostBatteryInfo? battery;

  static HostDetailsData fromJson(Map<String, Object?> raw) {
    return HostDetailsData(
      version: raw['version'] as String? ?? '',
      commit: raw['commit'] as String? ?? '',
      build: raw['build'] as String? ?? '',
      platform: raw['platform'] as String? ?? '',
      arch: raw['arch'] as String? ?? '',
      edition: raw['edition'] as String? ?? '',
      managed: raw['managed'] == true,
      pid: (raw['pid'] as num?)?.toInt() ?? 0,
      startedAtMs: (raw['startedAt'] as num?)?.toInt() ?? 0,
      home: raw['home'] as String? ?? '',
      terminals: (raw['terminals'] as num?)?.toInt() ?? 0,
      runningTerminals: (raw['runningTerminals'] as num?)?.toInt() ?? 0,
      daemonMemoryKB: (raw['daemonMemoryKB'] as num?)?.toInt() ?? 0,
      battery: HostBatteryInfo.tryParse(raw['battery']),
    );
  }
}

class HostMemoryData {
  const HostMemoryData({
    required this.totalKB,
    required this.workspaces,
    required this.truncated,
  });

  final int totalKB;
  final List<HostMemoryWorkspace> workspaces;
  final bool truncated;

  static HostMemoryData fromJson(Map<String, Object?> raw) {
    final list = <HostMemoryWorkspace>[];
    final ws = raw['workspaces'];
    if (ws is List) {
      for (final item in ws) {
        if (item is Map) {
          list.add(
            HostMemoryWorkspace.fromJson(Map<String, Object?>.from(item)),
          );
        }
      }
    }
    return HostMemoryData(
      totalKB: (raw['totalKB'] as num?)?.toInt() ?? 0,
      workspaces: list,
      truncated: raw['truncated'] == true,
    );
  }
}

class HostMemoryWorkspace {
  const HostMemoryWorkspace({
    required this.id,
    required this.label,
    required this.kb,
    required this.terminals,
  });

  final String id;
  final String label;
  final int kb;
  final List<HostMemoryTerminal> terminals;

  static HostMemoryWorkspace fromJson(Map<String, Object?> raw) {
    final terms = <HostMemoryTerminal>[];
    final rawTerms = raw['terminals'];
    if (rawTerms is List) {
      for (final item in rawTerms) {
        if (item is Map) {
          terms.add(
            HostMemoryTerminal.fromJson(Map<String, Object?>.from(item)),
          );
        }
      }
    }
    return HostMemoryWorkspace(
      id: raw['id'] as String? ?? '',
      label: raw['label'] as String? ?? '',
      kb: (raw['kb'] as num?)?.toInt() ?? 0,
      terminals: terms,
    );
  }
}

class HostMemoryTerminal {
  const HostMemoryTerminal({
    required this.id,
    required this.title,
    required this.agent,
    required this.kb,
    required this.procs,
  });

  final String id;
  final String title;
  final String agent;
  final int kb;
  final List<HostMemoryProc> procs;

  static HostMemoryTerminal fromJson(Map<String, Object?> raw) {
    final procs = <HostMemoryProc>[];
    final rawProcs = raw['procs'];
    if (rawProcs is List) {
      for (final item in rawProcs) {
        if (item is Map) {
          procs.add(HostMemoryProc.fromJson(Map<String, Object?>.from(item)));
        }
      }
    }
    return HostMemoryTerminal(
      id: raw['id'] as String? ?? '',
      title: raw['title'] as String? ?? '',
      agent: raw['agent'] as String? ?? '',
      kb: (raw['kb'] as num?)?.toInt() ?? 0,
      procs: procs,
    );
  }
}

/// 对应服务端 rpc.DaemonMemoryProc：同名进程按内核短名合并计数（name / kb / count）。
class HostMemoryProc {
  const HostMemoryProc({
    required this.name,
    required this.kb,
    required this.count,
  });

  final String name;
  final int kb;
  final int count;

  static HostMemoryProc fromJson(Map<String, Object?> raw) {
    final count = (raw['count'] as num?)?.toInt() ?? 1;
    return HostMemoryProc(
      name: raw['name'] as String? ?? '',
      kb: (raw['kb'] as num?)?.toInt() ?? 0,
      count: count < 1 ? 1 : count,
    );
  }
}

/// 已连接主机详情页：展示平台/形态/版本/PID/运行时长、托管无头节点开机自启状态与开关，以及终端内存明细。
class HostDetailsScreen extends StatefulWidget {
  const HostDetailsScreen({super.key, required this.model});

  final PosseAppModel model;

  @override
  State<HostDetailsScreen> createState() => _HostDetailsScreenState();
}

class _HostDetailsScreenState extends State<HostDetailsScreen> {
  HostDetailsData? _info;

  HostMemoryData? _memory;
  PhoneRpc? _memoryRpc;
  String? _memoryComputerId;
  bool _loadingInfo = true;
  bool _loadingMemory = false;
  bool _infoInFlight = false;
  bool _memoryInFlight = false;
  bool _memoryQueued = false;
  bool _memoryQueuedSilent = true;
  bool _infoUnsupported = false;
  bool _memoryUnsupported = false;

  Object? _infoError;
  Object? _memoryError;

  final Set<String> _expanded = {};
  final Set<String> _loadedExpanded = {};
  final Set<String> _loadingTerminals = {};
  final Map<String, Object> _terminalExpandErrors = {};
  Timer? _pollTimer;
  int _loadGen = 0;
  int _memGen = 0;
  int _computerEpoch = 0;

  PhoneRpc? _boundRpc;
  String? _boundComputerId;
  bool _hadLatencyRow = false;

  @override
  void initState() {
    super.initState();
    _boundRpc = widget.model.rpc;
    _boundComputerId = widget.model.activeId;
    _hadLatencyRow = widget.model.latency != null || widget.model.unresponsive;
    widget.model.addListener(_onModelChanged);
    widget.model.latencyNotifier.addListener(_onLatencyChanged);
    _pollTimer = Timer.periodic(_autoRefreshInterval, (_) {
      if (!mounted ||
          widget.model.rpc == null ||
          _infoInFlight ||
          _memoryInFlight ||
          (_infoUnsupported && _memoryUnsupported)) {
        return;
      }
      // 页面被其它路由（如打开的会话页）盖住时暂停后台采样。
      if (ModalRoute.of(context)?.isCurrent == false) {
        return;
      }
      unawaited(_refreshAll(silent: true));
    });
    unawaited(_refreshAll());
  }

  @override
  void dispose() {
    _pollTimer?.cancel();
    widget.model.removeListener(_onModelChanged);
    widget.model.latencyNotifier.removeListener(_onLatencyChanged);
    _loadGen++;
    _memGen++;
    super.dispose();
  }

  void _onLatencyChanged() {
    if (!mounted) return;
    final hasLatency =
        widget.model.latency != null || widget.model.unresponsive;
    if (hasLatency == _hadLatencyRow) return;
    _hadLatencyRow = hasLatency;
    // route 为空时外层连接行依赖 hasLatency 决定是否入列，布尔翻转时重建一次以保持分隔线一致。
    if (routeLabel(
          context.l10n,
          widget.model.connectedUrl,
          peerRoute: widget.model.tailscalePeerRoute,
        ) ==
        null) {
      setState(() {});
    }
  }

  void _onModelChanged() {
    if (!mounted) return;
    final nowRpc = widget.model.rpc;
    final nowComputerId = widget.model.activeId;
    final computerChanged = nowComputerId != _boundComputerId;
    final rpcChanged = !identical(nowRpc, _boundRpc);
    if (!computerChanged && !rpcChanged) {
      setState(() {});
      return;
    }

    _boundRpc = nowRpc;
    _boundComputerId = nowComputerId;
    // 切换电脑时递增页面代次并清空旧主机数据，确保迟到旧回执绝不干扰新主机状态。
    if (computerChanged) {
      _computerEpoch++;
      _loadGen++;
      _memGen++;
      _info = null;
      _memory = null;
      _memoryRpc = null;
      _memoryComputerId = null;
      _infoInFlight = false;
      _memoryInFlight = false;
      _memoryQueued = false;
      _expanded.clear();
      _loadedExpanded.clear();
      _loadingTerminals.clear();
      _terminalExpandErrors.clear();
      _infoUnsupported = false;
      _memoryUnsupported = false;
      _infoError = null;
      _memoryError = null;
    } else if (rpcChanged) {
      _infoInFlight = false;
      _memoryInFlight = false;
      _memoryQueued = false;
    }

    if (nowRpc != null) {
      unawaited(_refreshAll());
    } else {
      _loadGen++;
      _memGen++;
      setState(() {
        _loadingInfo = false;
        _loadingMemory = false;
        _infoInFlight = false;
        _memoryInFlight = false;
        _memoryQueued = false;
        _loadingTerminals.clear();
      });
    }
  }

  Future<void> _refreshAll({bool silent = false}) async {
    final rpc = widget.model.rpc;
    final computerId = widget.model.activeId;
    if (rpc == null) {
      if (mounted) {
        setState(() {
          _loadingInfo = false;
          _loadingMemory = false;
          _infoInFlight = false;
          _memoryInFlight = false;
          _memoryQueued = false;
          _loadingTerminals.clear();
        });
      }
      return;
    }
    if (silent && (_infoInFlight || _memoryInFlight)) {
      return;
    }
    final gen = ++_loadGen;
    if (mounted && !silent) {
      setState(() {
        _loadingInfo = true;
        _loadingMemory = true;
        _infoError = null;
        _memoryError = null;
        _terminalExpandErrors.clear();
      });
    }
    final epoch = _computerEpoch;
    final futures = <Future<void>>[
      _fetchInfo(rpc, computerId, epoch, gen, silent: silent),
    ];
    if (_memoryInFlight) {
      _memoryQueued = true;
      _memoryQueuedSilent = _memoryQueuedSilent && silent;
    } else {
      final memGen = ++_memGen;
      final expanded = _expanded.toList()..sort();
      futures.add(
        _fetchMemory(rpc, computerId, epoch, memGen, expanded, silent: silent),
      );
    }
    await Future.wait(futures);
  }

  Future<void> _fetchInfo(
    PhoneRpc rpc,
    String? computerId,
    int epoch,
    int gen, {
    required bool silent,
  }) async {
    _infoInFlight = true;
    try {
      final raw = await rpc.call('posse.host.info', const {});
      if (!mounted ||
          epoch != _computerEpoch ||
          gen != _loadGen ||
          !identical(widget.model.rpc, rpc) ||
          widget.model.activeId != computerId) {
        return;
      }
      final parsed = HostDetailsData.fromJson(raw);
      widget.model.syncHostBattery(parsed.battery);
      setState(() {
        _info = parsed;
        _infoUnsupported = false;
        _infoError = null;
        _loadingInfo = false;
      });
    } catch (err) {
      if (!mounted ||
          epoch != _computerEpoch ||
          gen != _loadGen ||
          !identical(widget.model.rpc, rpc) ||
          widget.model.activeId != computerId) {
        return;
      }
      setState(() {
        _loadingInfo = false;
        if (err is RpcException && err.missingMethod) {
          _infoUnsupported = true;
          _infoError = null;
        } else if (!silent || _info == null) {
          _infoError = err;
        }
      });
    } finally {
      if (mounted &&
          epoch == _computerEpoch &&
          gen == _loadGen &&
          identical(widget.model.rpc, rpc) &&
          widget.model.activeId == computerId) {
        _infoInFlight = false;
      }
    }
  }

  Future<void> _fetchMemory(
    PhoneRpc rpc,
    String? computerId,
    int epoch,
    int memGen,
    List<String> expanded, {
    required bool silent,
    Set<String> requestedExpandIds = const {},
  }) async {
    _memoryInFlight = true;
    try {
      final raw = await rpc.call(
        'posse.host.memory',
        expanded.isEmpty ? const {} : {'expanded': expanded},
      );
      if (!mounted ||
          epoch != _computerEpoch ||
          memGen != _memGen ||
          !identical(widget.model.rpc, rpc) ||
          widget.model.activeId != computerId) {
        return;
      }
      final parsed = HostMemoryData.fromJson(raw);
      final liveIds = <String>{
        for (final ws in parsed.workspaces)
          for (final t in ws.terminals) t.id,
      };
      setState(() {
        _memory = parsed;
        _memoryRpc = rpc;
        _memoryComputerId = computerId;
        _memoryUnsupported = false;
        _memoryError = null;
        _loadingMemory = false;
        _loadedExpanded
          ..retainAll(liveIds)
          ..addAll(expanded.where(liveIds.contains));
        _loadingTerminals.removeAll(expanded);
        _loadingTerminals.retainAll(liveIds);
        for (final id in expanded) {
          _terminalExpandErrors.remove(id);
        }
        _terminalExpandErrors.removeWhere((id, _) => !liveIds.contains(id));
      });
    } catch (err) {
      if (!mounted ||
          epoch != _computerEpoch ||
          memGen != _memGen ||
          !identical(widget.model.rpc, rpc) ||
          widget.model.activeId != computerId) {
        return;
      }
      setState(() {
        _loadingMemory = false;
        _loadingTerminals.removeAll(expanded);
        if (err is RpcException && err.missingMethod) {
          _memoryUnsupported = true;
          _memoryError = null;
        } else {
          for (final id in requestedExpandIds) {
            if (_expanded.contains(id)) {
              _terminalExpandErrors[id] = err;
            }
          }
          if ((!silent || _memory == null) && requestedExpandIds.isEmpty) {
            _memoryError = err;
          }
        }
      });
    } finally {
      final stillCurrent =
          mounted &&
          epoch == _computerEpoch &&
          memGen == _memGen &&
          identical(widget.model.rpc, rpc) &&
          widget.model.activeId == computerId;
      if (stillCurrent) {
        _memoryInFlight = false;
        if (_memoryQueued && !_memoryUnsupported) {
          _memoryQueued = false;
          final nextSilent = _memoryQueuedSilent;
          _memoryQueuedSilent = true;
          final nextGen = ++_memGen;
          final nextExpanded = _expanded.toList()..sort();
          final pendingIds = Set<String>.of(_loadingTerminals);
          unawaited(
            _fetchMemory(
              rpc,
              computerId,
              epoch,
              nextGen,
              nextExpanded,
              silent: nextSilent,
              requestedExpandIds: pendingIds,
            ),
          );
        }
      }
    }
  }

  Future<void> _toggleTerminal(HostMemoryTerminal term) async {
    if (_expanded.contains(term.id)) {
      setState(() {
        _expanded.remove(term.id);
        _loadingTerminals.remove(term.id);
        _terminalExpandErrors.remove(term.id);
      });
      return;
    }
    final rpc = widget.model.rpc;
    final computerId = widget.model.activeId;
    if (rpc == null) return;
    setState(() {
      _expanded.add(term.id);
      _terminalExpandErrors.remove(term.id);
      if (term.procs.isEmpty) {
        _loadingTerminals.add(term.id);
      }
    });
    // 已有内存采样在途时排队等待其结束再按最新 _expanded 补发，避免同时发出第 3 条请求撞服务端 2 席限流。
    if (_memoryInFlight) {
      _memoryQueued = true;
      _memoryQueuedSilent = false;
      return;
    }
    final epoch = _computerEpoch;
    final memGen = ++_memGen;
    final expanded = _expanded.toList()..sort();
    await _fetchMemory(
      rpc,
      computerId,
      epoch,
      memGen,
      expanded,
      silent: false,
      requestedExpandIds: {term.id},
    );
  }

  Future<void> _closeTerminal(
    BuildContext context,
    HostMemoryTerminal term,
    SessionTab? tab,
    String? agent,
    String label, {
    required PhoneRpc expectedRpc,
    required String? expectedComputerId,
    required int expectedEpoch,
  }) async {
    final l = context.l10n;
    final who = agent == null ? null : chatWho(l, 'assistant', agent);
    final subtitle = who == null
        ? null
        : closeSessionSubtitle(
            tab ??
                SessionTab(
                  worktreeId: '',
                  title: label,
                  terminalId: term.id,
                  agent: agent,
                ),
            who,
          );
    final ok = await showPosseConfirm(
      context,
      title: who == null
          ? l.sessionCloseTerminalConfirm
          : l.sessionCloseSessionConfirm,
      subtitle: subtitle,
      body: who == null
          ? l.sessionCloseTerminalBody(label)
          : l.sessionCloseSessionBody(who),
      confirm: l.commonClose,
      tone: ConfirmTone.danger,
    );
    if (!ok || !mounted) return;
    // 确认面板展示期间若已切换主机或连接代次，直接放弃发送，绝不把旧终端 ID 发给新主机。
    if (_computerEpoch != expectedEpoch ||
        widget.model.activeId != expectedComputerId ||
        !identical(widget.model.rpc, expectedRpc)) {
      return;
    }
    try {
      await expectedRpc.call('terminal.close', {'terminal': term.id});
    } catch (error) {
      if (mounted &&
          _computerEpoch == expectedEpoch &&
          widget.model.activeId == expectedComputerId &&
          identical(widget.model.rpc, expectedRpc)) {
        ScaffoldMessenger.of(this.context).showSnackBar(
          SnackBar(content: Text(friendlyError(error, this.context.l10n))),
        );
      }
      return;
    }
    if (!mounted ||
        _computerEpoch != expectedEpoch ||
        widget.model.activeId != expectedComputerId ||
        !identical(widget.model.rpc, expectedRpc)) {
      return;
    }
    setState(() {
      _expanded.remove(term.id);
      _loadedExpanded.remove(term.id);
      _loadingTerminals.remove(term.id);
      _terminalExpandErrors.remove(term.id);
    });
    if (tab != null) {
      unawaited(widget.model.refreshWorktrees());
    }
    unawaited(_refreshAll(silent: true));
  }

  SessionTab? _tabForTerminal(String termId) {
    for (final list in widget.model.tabs.values) {
      for (final tab in list) {
        if (tab.terminalId == termId) return tab;
      }
    }
    return null;
  }

  String _terminalLabel(
    AppLocalizations l,
    HostMemoryTerminal term,
    SessionTab? tab,
    String? agent,
  ) {
    if (tab != null) {
      final cleaned = cleanTitle(tab.title);
      if (cleaned.isNotEmpty) return cleaned;
    }
    final fromServer = cleanTitle(term.title);
    if (fromServer.isNotEmpty) return fromServer;
    if (agent != null && agent.isNotEmpty) {
      return chatWho(l, 'assistant', agent);
    }
    return l.sessionTerminal;
  }

  Future<void> _copyText(String text) async {
    await Clipboard.setData(ClipboardData(text: text));
    if (!mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(
      SnackBar(
        content: Text(context.l10n.hostDetailCopied),
        duration: const Duration(seconds: 2),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final computer = widget.model.current;
    final title = widget.model.labelOf(computer, l);
    final connected = widget.model.rpc != null;

    return Scaffold(
      appBar: AppBar(title: Text(title.isEmpty ? l.hostDetailsTitle : title)),
      body: SideSafe(
        child: !connected
            ? Center(
                child: Padding(
                  padding: const EdgeInsets.all(24),
                  child: Text(
                    l.hostDetailDisconnected,
                    textAlign: TextAlign.center,
                    style: TextStyle(fontSize: Fs.body, color: c.muted),
                  ),
                ),
              )
            : RefreshIndicator(
                color: c.accent,
                onRefresh: _refreshAll,
                child: ListView(
                  physics: const AlwaysScrollableScrollPhysics(),
                  padding: EdgeInsets.only(
                    top: 8,
                    bottom: 24 + MediaQuery.paddingOf(context).bottom,
                  ),
                  children: [
                    if (_infoUnsupported && _memoryUnsupported)
                      NoticeBar(l.hostDetailLegacyNote),
                    if (_infoError != null)
                      NoticeBar(friendlyError(_infoError!, l)),
                    _buildOverviewSection(context, c, l),
                    if (!_memoryUnsupported)
                      ..._buildResourceSections(context, c, l)
                    else if (!_infoUnsupported)
                      Section(
                        title: l.hostSectionResources,
                        children: [_fullWidthNote(c, l.hostDetailLegacyNote)],
                      ),
                  ],
                ),
              ),
      ),
    );
  }

  Widget _buildOverviewSection(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
  ) {
    final info = _info;
    final live = widget.model.hostStatus;
    final saved = widget.model.current;
    final platform = info?.platform.isNotEmpty == true
        ? info!.platform
        : (live?.platform.isNotEmpty == true
              ? live!.platform
              : (saved?.platform ?? ''));
    final arch = info?.arch.isNotEmpty == true
        ? info!.arch
        : (live?.arch ?? '');
    final edition = info?.edition.isNotEmpty == true
        ? info!.edition
        : (live?.edition.isNotEmpty == true
              ? live!.edition
              : (saved?.edition ?? ''));
    final managed = info?.managed ?? live?.managed ?? saved?.managed ?? false;
    final version = info?.version.isNotEmpty == true
        ? info!.version
        : (live?.version.isNotEmpty == true
              ? live!.version
              : (saved?.version ?? ''));
    final commit = info?.commit.isNotEmpty == true
        ? info!.commit
        : (live?.commit ?? '');

    final editionLabel = switch (edition) {
      'headless' =>
        managed ? l.hostEditionHeadlessManaged : l.hostEditionHeadlessCustom,
      'full' => l.hostEditionFull,
      _ => '',
    };
    final platformLabel = _formatPlatform(platform, arch);
    final versionLabel = commit.isNotEmpty && commit != 'dev'
        ? '$version (${commit.length > 7 ? commit.substring(0, 7) : commit})'
        : version;

    final rows = <Widget>[];
    final route = routeLabel(
      l,
      widget.model.connectedUrl,
      peerRoute: widget.model.tailscalePeerRoute,
    );
    if (route != null ||
        widget.model.latency != null ||
        widget.model.unresponsive) {
      rows.add(
        ValueListenableBuilder<int>(
          valueListenable: widget.model.latencyNotifier,
          builder: (context, _, _) {
            final hasLatency =
                widget.model.latency != null || widget.model.unresponsive;
            if (route == null && !hasLatency) return const SizedBox.shrink();
            return Padding(
              padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
              child: Row(
                children: [
                  Expanded(
                    child: Text(
                      l.hostFieldConnection,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(fontSize: Fs.body, color: c.muted),
                    ),
                  ),
                  const SizedBox(width: 12),
                  Expanded(
                    flex: 2,
                    child: Align(
                      alignment: Alignment.centerRight,
                      child: Wrap(
                        alignment: WrapAlignment.end,
                        crossAxisAlignment: WrapCrossAlignment.center,
                        spacing: 8,
                        runSpacing: 2,
                        children: [
                          if (route != null)
                            Text(
                              route,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: Fs.body,
                                color: c.text,
                              ),
                            ),
                          if (hasLatency)
                            FittedBox(
                              fit: BoxFit.scaleDown,
                              alignment: Alignment.centerRight,
                              child: LatencyLabel(
                                latency: widget.model.latency,
                                unresponsive: widget.model.unresponsive,
                                gap: 0,
                              ),
                            ),
                        ],
                      ),
                    ),
                  ),
                ],
              ),
            );
          },
        ),
      );
    }
    if (editionLabel.isNotEmpty) {
      rows.add(_kvRow(c, l.hostFieldEdition, editionLabel));
    }
    if (versionLabel.isNotEmpty) {
      rows.add(_kvRow(c, l.hostFieldVersion, versionLabel, monospace: true));
    }
    if (platformLabel.isNotEmpty) {
      rows.add(_kvRow(c, l.hostFieldPlatform, platformLabel));
    }
    final battery = info != null ? info.battery : widget.model.hostBattery;
    if (battery != null) {
      rows.add(
        MergeSemantics(
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
            child: Row(
              children: [
                Expanded(
                  child: Text(
                    l.hostFieldBattery,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(fontSize: Fs.body, color: c.muted),
                  ),
                ),
                const SizedBox(width: 12),
                Expanded(
                  flex: 2,
                  child: Align(
                    alignment: Alignment.centerRight,
                    child: Wrap(
                      alignment: WrapAlignment.end,
                      crossAxisAlignment: WrapCrossAlignment.center,
                      spacing: 6,
                      runSpacing: 2,
                      children: [
                        FittedBox(
                          fit: BoxFit.scaleDown,
                          alignment: Alignment.centerRight,
                          child: HostBatteryLabel(battery: battery, gap: 0),
                        ),
                        ExcludeSemantics(
                          child: Text(
                            batteryStateText(l, battery),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              fontSize: Fs.body,
                              color: battery.low ? c.danger : c.text,
                            ),
                          ),
                        ),
                      ],
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
      );
    }
    if (info != null && info.pid > 0) {
      final uptime = info.startedAtMs > 0
          ? _formatUptime(
              l,
              DateTime.now().difference(
                DateTime.fromMillisecondsSinceEpoch(info.startedAtMs),
              ),
            )
          : '';
      final procText = uptime.isNotEmpty
          ? '${l.hostProcessPid('${info.pid}')} · ${l.hostProcessUp(uptime)}'
          : l.hostProcessPid('${info.pid}');
      rows.add(_kvRow(c, l.hostFieldProcess, procText, monospace: true));
    }
    if (info != null && info.home.isNotEmpty) {
      rows.add(_copyPathRow(c, l.hostFieldDataDir, info.home));
    }
    if (rows.isEmpty && _loadingInfo) {
      rows.add(
        Padding(
          padding: const EdgeInsets.all(16),
          child: Row(
            children: [
              const HexSpinner(size: Ic.medium),
              const SizedBox(width: 8),
              Expanded(
                child: Text(
                  l.hostDetailLoading,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(fontSize: Fs.body, color: c.muted),
                ),
              ),
            ],
          ),
        ),
      );
    }
    return Section(title: l.hostSectionServer, children: rows);
  }

  List<Widget> _buildResourceSections(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
  ) {
    final info = _info;
    final mem = _memory;
    final summaryRows = <Widget>[];
    if (info != null && mem != null && info.daemonMemoryKB > 0) {
      summaryRows.add(
        _kvRow(
          c,
          l.hostResTotalMem,
          _formatMemoryKB(info.daemonMemoryKB + mem.totalKB),
          monospace: true,
          emphasize: true,
        ),
      );
    }
    if (info != null && info.daemonMemoryKB > 0) {
      summaryRows.add(
        _kvRow(
          c,
          l.hostResDaemonMem,
          _formatMemoryKB(info.daemonMemoryKB),
          monospace: true,
        ),
      );
    }
    if (mem != null) {
      summaryRows.add(
        _kvRow(
          c,
          l.hostResTermsMem,
          _formatMemoryKB(mem.totalKB),
          monospace: true,
        ),
      );
    }
    if (info != null) {
      summaryRows.add(
        _kvRow(
          c,
          l.hostResTerminals,
          l.hostResTerminalsCount(info.runningTerminals, info.terminals),
        ),
      );
    }
    if (_memoryError != null) {
      summaryRows.add(
        _fullWidthNote(c, friendlyError(_memoryError!, l), color: c.danger),
      );
    } else if (_loadingMemory && mem == null) {
      summaryRows.add(
        Padding(
          padding: const EdgeInsets.all(14),
          child: Row(
            children: [
              const HexSpinner(size: Ic.medium),
              const SizedBox(width: 8),
              Expanded(
                child: Text(
                  l.hostDetailLoading,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(fontSize: Fs.small, color: c.muted),
                ),
              ),
            ],
          ),
        ),
      );
    }

    final sections = <Widget>[
      Section(
        title: l.hostSectionResources,
        margin: EdgeInsets.fromLTRB(
          16,
          0,
          16,
          mem != null && mem.workspaces.isNotEmpty ? 12 : 20,
        ),
        children: summaryRows,
      ),
    ];

    if (mem != null && mem.workspaces.isNotEmpty) {
      for (var i = 0; i < mem.workspaces.length; i++) {
        final ws = mem.workspaces[i];
        final isLast = i == mem.workspaces.length - 1;
        sections.add(
          _buildWorkspaceCard(
            context,
            c,
            l,
            ws,
            bottomMargin: isLast && mem.truncated ? 6 : 12,
          ),
        );
      }
      if (mem.truncated) {
        sections.add(
          Padding(
            padding: const EdgeInsets.fromLTRB(20, 0, 20, 20),
            child: Text(
              l.hostResTruncated,
              style: TextStyle(
                fontSize: Fs.small,
                height: Lh.body,
                color: c.muted,
              ),
            ),
          ),
        );
      }
    }
    return sections;
  }

  Widget _buildWorkspaceCard(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
    HostMemoryWorkspace ws, {
    required double bottomMargin,
  }) {
    final memMaxW = MediaQuery.sizeOf(context).width * 0.35;
    return Column(
      key: ValueKey('host-ws-${ws.id}'),
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(20, 4, 20, 6),
          child: Row(
            children: [
              FileIconView(ws.label, size: Ic.small, dir: true),
              const SizedBox(width: 6),
              Expanded(
                child: Text(
                  ws.label,
                  style: TextStyle(
                    fontSize: Fs.small,
                    fontWeight: Fw.medium,
                    color: c.muted,
                  ),
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                ),
              ),
              const SizedBox(width: 8),
              ConstrainedBox(
                constraints: BoxConstraints(maxWidth: memMaxW),
                child: Text(
                  _formatMemoryKB(ws.kb),
                  textAlign: TextAlign.end,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: mono(Fs.small, color: c.muted),
                ),
              ),
            ],
          ),
        ),
        Section(
          inset: _termRowDividerInset,
          margin: EdgeInsets.fromLTRB(16, 0, 16, bottomMargin),
          children: [
            for (final term in ws.terminals)
              _buildTerminalRow(context, c, l, term),
          ],
        ),
      ],
    );
  }

  Widget _buildTerminalRow(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
    HostMemoryTerminal term,
  ) {
    final isOpen = _expanded.contains(term.id);
    final expandErr = _terminalExpandErrors[term.id];
    final isCounting =
        _loadingTerminals.contains(term.id) ||
        (isOpen &&
            term.procs.isEmpty &&
            expandErr == null &&
            !_loadedExpanded.contains(term.id));
    final tab = _tabForTerminal(term.id);
    final agent = (tab?.agent?.isNotEmpty == true)
        ? tab!.agent
        : (term.agent.isNotEmpty ? term.agent : null);
    final label = _terminalLabel(l, term, tab, agent);
    final memRpc = _memoryRpc;
    final memComputerId = _memoryComputerId;
    final canClose =
        memRpc != null &&
        identical(widget.model.rpc, memRpc) &&
        widget.model.activeId == memComputerId;
    final epoch = _computerEpoch;
    final memMaxW = MediaQuery.sizeOf(context).width * 0.35;

    return InkWell(
      onTap: () => unawaited(_toggleTerminal(term)),
      highlightColor: c.wash,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                AnimatedRotation(
                  turns: isOpen ? 0.25 : 0,
                  duration: reduceMotionOf(context)
                      ? Duration.zero
                      : const Duration(milliseconds: 150),
                  child: ReiconView(
                    Reicons.chevronRight,
                    size: Ic.small,
                    color: c.faint,
                  ),
                ),
                const SizedBox(width: 6),
                AgentTile(
                  agent: agent,
                  size: Ic.medium,
                  pinned: tab?.pinned == true,
                  lark: tab?.lark == true,
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: Text(
                    label,
                    style: TextStyle(fontSize: Fs.body, color: c.text),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
                const SizedBox(width: 8),
                ConstrainedBox(
                  constraints: BoxConstraints(maxWidth: memMaxW),
                  child: Text(
                    _formatMemoryKB(term.kb),
                    textAlign: TextAlign.end,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: mono(Fs.small, color: c.muted),
                  ),
                ),
              ],
            ),
            if (isOpen)
              Padding(
                padding: const EdgeInsets.only(left: 24, top: 8),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    if (isCounting && term.procs.isEmpty)
                      Row(
                        children: [
                          const HexSpinner(size: Ic.glyph),
                          const SizedBox(width: 6),
                          Flexible(
                            child: Text(
                              l.hostResCounting,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: Fs.small,
                                color: c.muted,
                              ),
                            ),
                          ),
                        ],
                      )
                    else if (term.procs.isNotEmpty)
                      for (final proc in term.procs)
                        Padding(
                          padding: const EdgeInsets.symmetric(vertical: 2),
                          child: Row(
                            children: [
                              Expanded(
                                child: Text(
                                  proc.count > 1
                                      ? l.hostResProcGroup(
                                          proc.name,
                                          proc.count,
                                        )
                                      : proc.name,
                                  style: mono(Fs.small, color: c.muted),
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                ),
                              ),
                              const SizedBox(width: 8),
                              ConstrainedBox(
                                constraints: BoxConstraints(maxWidth: memMaxW),
                                child: Text(
                                  _formatMemoryKB(proc.kb),
                                  textAlign: TextAlign.end,
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                  style: mono(Fs.small, color: c.faint),
                                ),
                              ),
                            ],
                          ),
                        )
                    else if (expandErr != null)
                      Text(
                        friendlyError(expandErr, l),
                        style: TextStyle(
                          fontSize: Fs.small,
                          height: Lh.body,
                          color: c.danger,
                        ),
                      )
                    else
                      Text(
                        l.hostResNoProcs,
                        style: TextStyle(fontSize: Fs.small, color: c.faint),
                      ),
                    if (tab != null || canClose) ...[
                      const SizedBox(height: 8),
                      Wrap(
                        spacing: 8,
                        runSpacing: 8,
                        children: [
                          if (tab != null)
                            _termActionChip(
                              icon: Reicons.openWith,
                              label: l.hostResOpenSession,
                              fg: c.accent,
                              bg: c.tint,
                              onTap: () =>
                                  openSession(context, widget.model, tab),
                            ),
                          if (canClose)
                            _termActionChip(
                              icon: Reicons.close,
                              label: l.commonClose,
                              fg: c.danger,
                              bg: c.soft(c.danger),
                              onTap: () => unawaited(
                                _closeTerminal(
                                  context,
                                  term,
                                  tab,
                                  agent,
                                  label,
                                  expectedRpc: memRpc,
                                  expectedComputerId: memComputerId,
                                  expectedEpoch: epoch,
                                ),
                              ),
                            ),
                        ],
                      ),
                    ],
                  ],
                ),
              ),
          ],
        ),
      ),
    );
  }

  Widget _termActionChip({
    required ReiconData icon,
    required String label,
    required Color fg,
    required Color bg,
    required VoidCallback onTap,
  }) {
    return Material(
      color: bg,
      borderRadius: BorderRadius.circular(Rd.button),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              ReiconView(icon, size: Ic.inline, color: fg),
              const SizedBox(width: 4),
              Flexible(
                child: Text(
                  label,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    fontSize: Fs.small,
                    fontWeight: Fw.medium,
                    color: fg,
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }

  Widget _copyPathRow(PosseColors c, String label, String path) {
    return InkWell(
      onTap: () => unawaited(_copyText(path)),
      highlightColor: c.wash,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.center,
          children: [
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    label,
                    style: TextStyle(fontSize: Fs.small, color: c.muted),
                  ),
                  const SizedBox(height: 2),
                  Text(
                    path,
                    style: mono(Fs.small, color: c.text),
                    maxLines: 3,
                    overflow: TextOverflow.ellipsis,
                  ),
                ],
              ),
            ),
            const SizedBox(width: 12),
            ReiconView(Reicons.copy, size: Ic.small, color: c.muted),
          ],
        ),
      ),
    );
  }

  Widget _fullWidthNote(PosseColors c, String text, {Color? color}) {
    return SizedBox(
      width: double.infinity,
      child: Padding(
        padding: const EdgeInsets.all(14),
        child: Text(
          text,
          style: TextStyle(
            fontSize: Fs.small,
            height: Lh.body,
            color: color ?? c.muted,
          ),
        ),
      ),
    );
  }

  Widget _kvRow(
    PosseColors c,
    String label,
    String value, {
    bool monospace = false,
    bool emphasize = false,
  }) {
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
      child: Row(
        children: [
          Expanded(
            flex: 2,
            child: Text(
              label,
              maxLines: 2,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(
                fontSize: Fs.body,
                fontWeight: emphasize ? Fw.medium : Fw.body,
                color: emphasize ? c.text : c.muted,
              ),
            ),
          ),
          const SizedBox(width: 12),
          Expanded(
            flex: 3,
            child: Text(
              value,
              textAlign: TextAlign.end,
              style: monospace
                  ? mono(
                      Fs.small,
                      color: c.text,
                    ).copyWith(fontWeight: emphasize ? Fw.medium : Fw.body)
                  : TextStyle(
                      fontSize: Fs.body,
                      fontWeight: emphasize ? Fw.medium : Fw.body,
                      color: c.text,
                    ),
              maxLines: 2,
              overflow: TextOverflow.ellipsis,
            ),
          ),
        ],
      ),
    );
  }
}

String _formatPlatform(String platform, String arch) {
  final os = switch (platform) {
    'darwin' => 'macOS',
    'linux' => 'Linux',
    _ => platform,
  };
  if (os.isEmpty) return '';
  if (arch.isEmpty) return os;
  return '$os ($arch)';
}

String _formatMemoryKB(int kb) {
  if (kb >= 1024 * 1024) {
    return '${(kb / (1024 * 1024)).toStringAsFixed(1)} GB';
  }
  if (kb >= 1024) {
    return '${(kb / 1024).toStringAsFixed(1)} MB';
  }
  return '$kb KB';
}

String _formatUptime(AppLocalizations l, Duration d) {
  if (d.inMinutes < 1) return l.hostUptimeSeconds;
  final days = d.inDays;
  final hours = d.inHours % 24;
  final mins = d.inMinutes % 60;
  if (days > 0) return l.hostUptimeDays(days, hours);
  if (hours > 0) return l.hostUptimeHours(hours, mins);
  return l.hostUptimeMins(mins);
}
