import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';

import '../app_state.dart';
import '../chat/anchor.dart';
import '../chat/chat.dart';
import '../chat/chat_image.dart';
import '../chat/context_meter.dart';
import '../chat/dock_widgets.dart';
import '../chat/merge.dart';
import '../chat/models.dart';
import '../chat/task_jump.dart';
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

const _historyPageSize = 60;
const _historyRetryCooldown = Duration(seconds: 3);
const _historyIndexingPollDelay = Duration(seconds: 2);
const _historyRowDividerInset = 52.0;
const _historyPrefetchExtent = 250.0;

class _TimeBucketState {
  _TimeBucketState({
    required this.index,
    required this.afterMs,
    required this.beforeMs,
    required this.totalCount,
  });

  final int index;
  final int afterMs;
  final int beforeMs;
  int totalCount;
  final List<HistorySession> sessions = [];
  String nextCursor = '';
  bool hasMore = false;
  bool userOpened = false;
  bool loading = false;
  String? error;
  DateTime? retryAfter;
}

class _FolderGroupState {
  _FolderGroupState({
    required this.label,
    required this.exactCwds,
    required this.totalCount,
    required this.latestAt,
  });

  final String label;
  final List<String> exactCwds;
  int totalCount;
  DateTime? latestAt;
  final List<HistorySession> sessions = [];
  String nextCursor = '';
  bool hasMore = false;
  bool dedicatedLoaded = false;
  bool loading = false;
  String? error;
  DateTime? retryAfter;
}

/// 合并一页新会话到 [target]，按服务端规范键 [historySessionKey] 去重并在命中同键时以新项替换旧项；
/// 返回新增条目数（用于防止服务端返回空增量时哨兵死循环）。
int _mergeHistorySessions(
  List<HistorySession> target,
  List<HistorySession> incoming,
) {
  final indexByKey = <String, int>{
    for (var i = 0; i < target.length; i++) historySessionKey(target[i]): i,
  };
  var added = 0;
  for (final s in incoming) {
    final key = historySessionKey(s);
    final existing = indexByKey[key];
    if (existing != null) {
      target[existing] = s;
    } else {
      indexByKey[key] = target.length;
      target.add(s);
      added++;
    }
  }
  return added;
}

class _HistoryScreenState extends State<HistoryScreen> {
  final _query = TextEditingController();
  final _scroll = ScrollController();
  Timer? _debounce;
  Timer? _indexingTimer;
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

  /// 是否已按服务端 posse.history.page.v1 进入游标分页模式。
  var _pagedMode = false;

  List<_TimeBucketState> _timeBuckets = const [];

  /// 服务端返回的原始目录汇总与归并后的文件夹组状态。
  List<HistoryFolderCount> _rawFolders = const [];
  List<_FolderGroupState> _folderGroups = const [];

  /// 记录上次连接的电脑 ID、在线状态与工作区签名，感知重连、切主机与 worktrees 晚到。
  String? _lastActiveId;
  var _hadRpc = false;
  var _lastWorktreesSig = '';

  String _worktreesSignature() => [
    for (final w in widget.model.worktrees) '${w.path}|${w.isChat}|${w.repo}',
  ].join('\n');

  void _onModelChanged() {
    if (!mounted) return;
    final activeId = widget.model.activeId;
    final hasRpc = widget.model.rpc != null;
    final wtSig = _worktreesSignature();

    final hostChanged = activeId != _lastActiveId;
    final reconnected = !_hadRpc && hasRpc;
    final worktreesChanged = wtSig != _lastWorktreesSig;

    _lastActiveId = activeId;
    _hadRpc = hasRpc;
    _lastWorktreesSig = wtSig;

    if (hostChanged || (reconnected && (_error != null || !_hasAnyContent))) {
      _open.clear();
      unawaited(_load());
      return;
    }
    if (reconnected) {
      // 重连恢复后清除因闪断挂起的单组错误，让 _LoadMoreSentinel 自动续拉。
      var clearedError = false;
      for (final b in _timeBuckets) {
        if (b.error != null) {
          b.error = null;
          b.retryAfter = null;
          clearedError = true;
        }
      }
      for (final g in _folderGroups) {
        if (g.error != null) {
          g.error = null;
          g.retryAfter = null;
          clearedError = true;
        }
      }
      if (clearedError) {
        setState(() {});
        return;
      }
    }
    if (worktreesChanged &&
        _pagedMode &&
        widget.cwd == null &&
        widget.model.settings.historyByFolder &&
        _query.text.trim().isEmpty &&
        _rawFolders.isNotEmpty) {
      setState(() {
        _rebuildFolderGroups(preserveLoaded: true);
      });
      _ensureOpenFolderGroupsLoaded(_seq);
      return;
    }
    setState(() {});
  }

  bool get _hasAnyContent {
    if (_query.text.trim().isNotEmpty || !_pagedMode) {
      return _sessions.isNotEmpty;
    }
    if (widget.cwd == null && widget.model.settings.historyByFolder) {
      return _folderGroups.any((g) => g.totalCount > 0 || g.sessions.isNotEmpty);
    }
    return _timeBuckets.any((b) => b.totalCount > 0 || b.sessions.isNotEmpty);
  }

  bool get _hasPagedDeeper {
    for (var i = 0; i < _timeBuckets.length; i++) {
      final b = _timeBuckets[i];
      if (b.sessions.length > _historyPageSize) return true;
      // 用户已手动展开非首时间桶并拉出数据时，不让后台 2 秒静默补拉覆盖清空该桶。
      if (i > 0 && b.userOpened && (b.sessions.isNotEmpty || b.loading)) {
        return true;
      }
    }
    for (final g in _folderGroups) {
      if (g.sessions.length > _historyPageSize) return true;
    }
    return false;
  }

  @override
  void initState() {
    super.initState();
    _lastActiveId = widget.model.activeId;
    _hadRpc = widget.model.rpc != null;
    _lastWorktreesSig = _worktreesSignature();
    widget.model.addListener(_onModelChanged);
    unawaited(widget.model.refreshAgents());
    unawaited(_load());
  }

  @override
  void didUpdateWidget(HistoryScreen oldWidget) {
    super.didUpdateWidget(oldWidget);
    final modelChanged = oldWidget.model != widget.model;
    final cwdChanged = oldWidget.cwd != widget.cwd;
    if (modelChanged) {
      oldWidget.model.removeListener(_onModelChanged);
      _lastActiveId = widget.model.activeId;
      _hadRpc = widget.model.rpc != null;
      _lastWorktreesSig = _worktreesSignature();
      widget.model.addListener(_onModelChanged);
      unawaited(widget.model.refreshAgents());
    }
    if (modelChanged || cwdChanged) {
      _debounce?.cancel();
      _open.clear();
      _resetPagingState();
      unawaited(_load());
    }
  }

  @override
  void dispose() {
    widget.model.removeListener(_onModelChanged);
    _debounce?.cancel();
    _indexingTimer?.cancel();
    _query.dispose();
    _scroll.dispose();
    super.dispose();
  }

  void _scrollToTop() {
    if (_scroll.hasClients && _scroll.offset > 0) {
      _scroll.jumpTo(0);
    }
  }

  void _resetPagingState() {
    _timeBuckets = const [];
    _rawFolders = const [];
    _folderGroups = const [];
  }

  void _scheduleIndexingFollowUp(int seq, bool indexing) {
    _indexingTimer?.cancel();
    _indexingTimer = null;
    if (!indexing || !mounted || seq != _seq) return;
    if (_query.text.trim().isNotEmpty) return;
    // 用户已经翻入深页时不再用首屏刷新打断浏览；空屏或仍在首屏顶部时静默跟进索引完成。
    if (_hasPagedDeeper) return;
    _indexingTimer = Timer(_historyIndexingPollDelay, () {
      if (!mounted || seq != _seq) return;
      unawaited(_load(silent: true));
    });
  }

  List<(String, String)> _folderRoots(AppLocalizations l) => [
    for (final w in widget.model.worktrees)
      (w.path, w.isChat ? l.homeDrafts : w.repo),
  ];

  void _rebuildFolderGroups({
    List<HistorySession> seedSessions = const [],
    bool preserveLoaded = false,
  }) {
    final l = context.l10n;
    final roots = _folderRoots(l);
    final oldByLabel = preserveLoaded
        ? {for (final g in _folderGroups) g.label: g}
        : const <String, _FolderGroupState>{};

    final agg = <String, ({List<String> cwds, int count, DateTime? latest})>{};
    for (final fc in _rawFolders) {
      final label = historyFolderLabel(l, fc.cwd, roots);
      final prev = agg[label];
      if (prev == null) {
        agg[label] = (cwds: [fc.cwd], count: fc.count, latest: fc.latestAt);
      } else {
        if (!prev.cwds.contains(fc.cwd)) prev.cwds.add(fc.cwd);
        final latest =
            (fc.latestAt != null &&
                (prev.latest == null || fc.latestAt!.isAfter(prev.latest!)))
            ? fc.latestAt
            : prev.latest;
        agg[label] = (
          cwds: prev.cwds,
          count: prev.count + fc.count,
          latest: latest,
        );
      }
    }

    final nextGroups = <_FolderGroupState>[];
    for (final entry in agg.entries) {
      final cwds = List<String>.of(entry.value.cwds)..sort();
      final g = _FolderGroupState(
        label: entry.key,
        exactCwds: cwds,
        totalCount: entry.value.count,
        latestAt: entry.value.latest,
      );
      final old = oldByLabel[entry.key];
      if (old != null && _sameStringList(old.exactCwds, cwds)) {
        g.sessions.addAll(old.sessions);
        g.nextCursor = old.nextCursor;
        g.dedicatedLoaded = old.dedicatedLoaded;
        g.hasMore = g.dedicatedLoaded
            ? old.hasMore
            : g.sessions.length < g.totalCount;
      } else {
        g.hasMore = g.sessions.length < g.totalCount;
      }
      nextGroups.add(g);
    }

    // 按各组最新会话时间降序排，无时间排后。
    nextGroups.sort((a, b) {
      final x = a.latestAt, y = b.latestAt;
      if (x == null && y == null) return a.label.compareTo(b.label);
      if (x == null) return 1;
      if (y == null) return -1;
      final cmp = y.compareTo(x);
      return cmp != 0 ? cmp : a.label.compareTo(b.label);
    });

    if (seedSessions.isNotEmpty) {
      final byLabel = {for (final g in nextGroups) g.label: g};
      for (final s in seedSessions) {
        final g = byLabel[historyFolderLabel(l, s.cwd, roots)];
        if (g == null) continue;
        // 静默补拉保留已拉齐分组时，不让全局首屏种子覆盖或打乱已完整分页的会话列表。
        if (preserveLoaded && g.dedicatedLoaded) continue;
        _mergeHistorySessions(g.sessions, [s]);
      }
      for (final g in nextGroups) {
        if (preserveLoaded && g.dedicatedLoaded) continue;
        g.hasMore = g.sessions.length < g.totalCount;
      }
    }
    _folderGroups = nextGroups;
  }

  static bool _sameStringList(List<String> a, List<String> b) {
    if (a.length != b.length) return false;
    for (var i = 0; i < a.length; i++) {
      if (a[i] != b[i]) return false;
    }
    return true;
  }

  void _ensureOpenFolderGroupsLoaded(int seq) {
    for (var i = 0; i < _folderGroups.length; i++) {
      final g = _folderGroups[i];
      final open = _open[g.label] ?? (i == 0);
      if (open &&
          !g.dedicatedLoaded &&
          !g.loading &&
          g.sessions.length < g.totalCount) {
        unawaited(_loadFolderGroupPage(g, seq: seq, initial: true));
      }
    }
  }

  Future<void> _load({bool silent = false}) async {
    final seq = ++_seq;
    _indexingTimer?.cancel();
    _indexingTimer = null;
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
    if (!silent) {
      setState(() => _loading = true);
    }

    // 冷启动或重连后 status.get 可能仍在飞行中：单飞等待确认 posse.history.page.v1，避免误抢发 limit: 0 全量包。
    if (widget.model.hostStatus == null) {
      await widget.model.ensureHostStatus();
      if (!mounted || seq != _seq) return;
      if (!identical(rpc, widget.model.rpc)) {
        if (widget.model.rpc != null) {
          return _load(silent: silent);
        }
        setState(() {
          _loading = false;
          if (!_hasAnyContent) _error = context.l10n.errorNotConnected;
        });
        return;
      }
    }

    final q = _query.text.trim();
    final agent = _agent;
    final cwd = widget.cwd;
    final supportsPage = widget.model.supportsHistoryPage;
    final byFolder = cwd == null && widget.model.settings.historyByFolder;

    try {
      if (q.isNotEmpty) {
        final result = await rpc.call('history.search', {
          'query': q,
          'agent': agent,
          'cwd': ?cwd,
          'limit': 100,
          if (supportsPage) 'compactPreview': true,
        });
        if (!mounted || seq != _seq) return;
        if (!silent) await routeSettled(context);
        if (!mounted || seq != _seq) return;
        final parsed = parseHistoryPage(result);
        setState(() {
          _pagedMode = supportsPage;
          _resetPagingState();
          _sessions = parsed.sessions;
          _any = parsed.any;
          _error = null;
          _loading = false;
        });
        return;
      }

      if (!supportsPage) {
        final result = await rpc.call('history.list', {
          'agent': agent,
          'cwd': ?cwd,
          'limit': 0, // 旧版服务端不支持游标分页，保持全量拉取
        });
        if (!mounted || seq != _seq) return;
        if (!silent) await routeSettled(context);
        if (!mounted || seq != _seq) return;
        final parsed = parseHistoryPage(result);
        setState(() {
          _pagedMode = false;
          _resetPagingState();
          _sessions = parsed.sessions;
          _any = parsed.any;
          _error = null;
          _loading = false;
        });
        return;
      }

      // 新版游标分页首屏请求（项目详情页同样使用 timeBounds 分桶，避免折叠组不撑高视口引发瀑布拉穿）
      final bounds = computeHistoryTimeBounds(DateTime.now());
      final params = <String, Object?>{
        'agent': agent,
        'cwd': ?cwd,
        'limit': _historyPageSize,
        'staleOk': true,
        'compactPreview': true,
        if (!byFolder) 'timeBounds': bounds,
        if (cwd == null && byFolder) 'includeFolders': true,
      };
      final result = await rpc.call('history.list', params);
      if (!mounted || seq != _seq) return;
      if (!silent) await routeSettled(context);
      if (!mounted || seq != _seq) return;
      final page = parseHistoryPage(result);

      setState(() {
        _pagedMode = true;
        _any = false;
        _error = null;
        _loading = false;

        if (byFolder) {
          _timeBuckets = const [];
          _sessions = const [];
          _rawFolders = page.folders ?? const [];
          _rebuildFolderGroups(
            seedSessions: page.sessions,
            preserveLoaded: silent,
          );
        } else {
          _rawFolders = const [];
          _folderGroups = const [];
          _sessions = const [];
          final counts = page.timeCounts ?? const [0, 0, 0, 0, 0];
          final buckets = <_TimeBucketState>[
            _TimeBucketState(
              index: 0,
              afterMs: bounds[0],
              beforeMs: 0,
              totalCount: counts[0],
            ),
            _TimeBucketState(
              index: 1,
              afterMs: bounds[1],
              beforeMs: bounds[0],
              totalCount: counts[1],
            ),
            _TimeBucketState(
              index: 2,
              afterMs: bounds[2],
              beforeMs: bounds[1],
              totalCount: counts[2],
            ),
            _TimeBucketState(
              index: 3,
              afterMs: bounds[3],
              beforeMs: bounds[2],
              totalCount: counts[3],
            ),
            _TimeBucketState(
              index: 4,
              afterMs: 0,
              beforeMs: bounds[3],
              totalCount: counts[4],
            ),
          ];
          var lastBucketIdx = -1;
          for (final s in page.sessions) {
            final idx = historyTimeBucketIndex(s.latest, bounds);
            _mergeHistorySessions(buckets[idx].sessions, [s]);
            lastBucketIdx = idx;
          }
          for (final b in buckets) {
            // 若服务端未下发 timeCounts（极端情况），退化按会话自身计数
            if (b.totalCount < b.sessions.length) {
              b.totalCount = b.sessions.length;
            }
            b.hasMore = b.sessions.length < b.totalCount;
          }
          if (page.hasMore &&
              page.nextCursor.isNotEmpty &&
              lastBucketIdx >= 0 &&
              buckets[lastBucketIdx].hasMore) {
            buckets[lastBucketIdx].nextCursor = page.nextCursor;
          }
          _timeBuckets = [
            for (final b in buckets)
              if (b.totalCount > 0 || b.sessions.isNotEmpty) b,
          ];
        }
      });

      if (byFolder) {
        _ensureOpenFolderGroupsLoaded(seq);
      }
      _scheduleIndexingFollowUp(seq, page.indexing);
    } catch (e) {
      if (!mounted || seq != _seq) return;
      // 请求期间若发生 WS→QUIC 热升级，旧连接断链不应显示错误，直接切到新连接重试。
      if (!identical(rpc, widget.model.rpc) && widget.model.rpc != null) {
        return _load(silent: silent);
      }
      if (silent && _hasAnyContent) return;
      setState(() {
        _loading = false;
        _error = e is RpcException && e.missingMethod
            ? context.l10n.historyOldPosse
            : friendlyError(e, context.l10n);
      });
    }
  }

  Future<void> _loadBucketPage(
    _TimeBucketState bucket, {
    bool manual = false,
  }) async {
    final seq = _seq;
    final rpc = widget.model.rpc;
    if (bucket.loading || !bucket.hasMore) return;
    if (rpc == null) {
      setState(() => bucket.error = context.l10n.errorNotConnected);
      return;
    }
    if (!manual &&
        bucket.retryAfter != null &&
        DateTime.now().isBefore(bucket.retryAfter!)) {
      return;
    }
    setState(() {
      bucket.loading = true;
      bucket.error = null;
      if (manual) bucket.retryAfter = null;
    });
    try {
      final params = <String, Object?>{
        'agent': _agent,
        'cwd': ?widget.cwd,
        'limit': _historyPageSize,
        'staleOk': true,
        'compactPreview': true,
        if (bucket.afterMs > 0) 'afterMs': bucket.afterMs,
        if (bucket.beforeMs > 0) 'beforeMs': bucket.beforeMs,
        if (bucket.nextCursor.isNotEmpty) 'cursor': bucket.nextCursor,
      };
      final result = await rpc.call('history.list', params);
      if (!mounted || seq != _seq) return;
      final page = parseHistoryPage(result);
      setState(() {
        final added = _mergeHistorySessions(bucket.sessions, page.sessions);
        if (page.total != null && page.total! >= bucket.sessions.length) {
          bucket.totalCount = page.total!;
        } else if (bucket.sessions.length > bucket.totalCount) {
          bucket.totalCount = bucket.sessions.length;
        }
        bucket.nextCursor = page.nextCursor;
        bucket.hasMore =
            added > 0 && page.hasMore && page.nextCursor.isNotEmpty;
        bucket.loading = false;
        bucket.error = null;
        bucket.retryAfter = null;
      });
    } catch (e) {
      if (!mounted || seq != _seq) return;
      if (!identical(rpc, widget.model.rpc) && widget.model.rpc != null) {
        bucket.loading = false;
        return _loadBucketPage(bucket, manual: manual);
      }
      setState(() {
        bucket.loading = false;
        bucket.retryAfter = DateTime.now().add(_historyRetryCooldown);
        bucket.error = friendlyError(e, context.l10n);
      });
    }
  }

  Future<void> _loadFolderGroupPage(
    _FolderGroupState group, {
    int? seq,
    bool initial = false,
    bool manual = false,
  }) async {
    final targetSeq = seq ?? _seq;
    final rpc = widget.model.rpc;
    if (group.loading) return;
    if (!initial && !group.hasMore) return;
    if (rpc == null) {
      setState(() => group.error = context.l10n.errorNotConnected);
      return;
    }
    if (group.exactCwds.isEmpty) {
      setState(() => group.hasMore = false);
      return;
    }
    if (!manual &&
        group.retryAfter != null &&
        DateTime.now().isBefore(group.retryAfter!)) {
      return;
    }
    setState(() {
      group.loading = true;
      group.error = null;
      if (manual) group.retryAfter = null;
    });
    try {
      final isFirstDedicated = initial || !group.dedicatedLoaded;
      final params = <String, Object?>{
        'agent': _agent,
        'exactCwds': group.exactCwds,
        'limit': _historyPageSize,
        'staleOk': true,
        'compactPreview': true,
        if (!isFirstDedicated && group.nextCursor.isNotEmpty)
          'cursor': group.nextCursor,
      };
      final result = await rpc.call('history.list', params);
      if (!mounted || targetSeq != _seq) return;
      final page = parseHistoryPage(result);
      setState(() {
        if (isFirstDedicated) {
          group.sessions
            ..clear()
            ..addAll(page.sessions);
          group.dedicatedLoaded = true;
          group.hasMore = page.hasMore && page.nextCursor.isNotEmpty;
        } else {
          final added = _mergeHistorySessions(group.sessions, page.sessions);
          group.hasMore =
              added > 0 && page.hasMore && page.nextCursor.isNotEmpty;
        }
        if (page.total != null && page.total! >= group.sessions.length) {
          group.totalCount = page.total!;
        } else if (group.sessions.length > group.totalCount) {
          group.totalCount = group.sessions.length;
        }
        group.nextCursor = page.nextCursor;
        group.loading = false;
        group.error = null;
        group.retryAfter = null;
      });
    } catch (e) {
      if (!mounted || targetSeq != _seq) return;
      if (!identical(rpc, widget.model.rpc) && widget.model.rpc != null) {
        group.loading = false;
        return _loadFolderGroupPage(
          group,
          seq: targetSeq,
          initial: initial,
          manual: manual,
        );
      }
      setState(() {
        group.loading = false;
        group.retryAfter = DateTime.now().add(_historyRetryCooldown);
        group.error = friendlyError(e, context.l10n);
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
    final legacyGroups = (!searching && !_pagedMode)
        ? (byFolder
              ? groupHistoryByFolder(
                  context.l10n,
                  _sessions,
                  _folderRoots(context.l10n),
                )
              : groupHistory(context.l10n, _sessions, now))
        : const <(String, List<HistorySession>)>[];
    final agent = _agent;
    if (widget.cwd != null) {
      return Column(
        children: [
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: _searchField(),
          ),
          Expanded(
            child: _body(c, searching, byFolder, legacyGroups, agent, now),
          ),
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
                    _scrollToTop();
                    if (_pagedMode || widget.model.supportsHistoryPage) {
                      setState(() {
                        _open.clear();
                        _resetPagingState();
                      });
                      unawaited(_load());
                    } else {
                      setState(_open.clear);
                    }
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
      body: SideSafe(
        child: _body(c, searching, byFolder, legacyGroups, agent, now),
      ),
    );
  }

  Widget _searchField() {
    return PosseSearchField(
      controller: _query,
      hintText: context.l10n.historySearchHint,
      // 已有结果时重读，转圈放在搜索框里，不挤动下面的列表
      loading: _loading && _hasAnyContent,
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
    bool byFolder,
    List<(String, List<HistorySession>)> legacyGroups,
    String agent,
    DateTime now,
  ) {
    final hasContent = _hasAnyContent;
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
          child: _loading && !hasContent
              ? const Center(child: PosseLoader())
              : !hasContent && _error == null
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
                  controller: _scroll,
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
                    else if (_pagedMode && !byFolder)
                      for (final (i, bucket) in _timeBuckets.indexed)
                        ..._pagedTimeGroup(context, bucket, i == 0, now)
                    else if (_pagedMode && byFolder)
                      for (final (i, group) in _folderGroups.indexed)
                        ..._pagedFolderGroup(context, group, i == 0, now)
                    else
                      for (final (i, (label, list)) in legacyGroups.indexed)
                        ..._group(context, label, list, i == 0, now),
                    const SliverToBoxAdapter(child: SizedBox(height: 24)),
                  ],
                ),
        ),
      ],
    );
  }

  Widget _pagedSectionSliver(
    BuildContext context, {
    required List<HistorySession> sessions,
    required DateTime now,
    Widget? sentinel,
  }) {
    final c = PosseColors.of(context);
    const radius = Radius.circular(Rd.card);
    final hasTail = sentinel != null;
    final total = sessions.length + (hasTail ? 1 : 0);
    return SliverList.builder(
      itemCount: total,
      itemBuilder: (context, i) {
        if (i == sessions.length) return sentinel!;
        final first = i == 0;
        final last = i == sessions.length - 1;
        final row = _row(context, sessions[i], now);
        return Padding(
          padding: EdgeInsets.fromLTRB(
            16,
            0,
            16,
            last ? (hasTail ? 0 : 20) : 0,
          ),
          child: Material(
            color: c.card,
            borderRadius: BorderRadius.vertical(
              top: first ? radius : Radius.zero,
              bottom: last ? radius : Radius.zero,
            ),
            clipBehavior: Clip.antiAlias,
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                row,
                if (!last)
                  Padding(
                    padding: const EdgeInsets.only(
                      left: _historyRowDividerInset,
                    ),
                    child: Divider(height: 1, thickness: 1, color: c.line),
                  ),
              ],
            ),
          ),
        );
      },
    );
  }

  List<Widget> _pagedTimeGroup(
    BuildContext context,
    _TimeBucketState bucket,
    bool first,
    DateTime now,
  ) {
    final label = historyTimeBucketLabel(context.l10n, bucket.index);
    final open = _open[label] ?? first;
    final showSentinel =
        open && (bucket.hasMore || bucket.loading || bucket.error != null);
    final sentinel = showSentinel
        ? _LoadMoreSentinel(
            key: ValueKey('tb-$_seq-${bucket.index}'),
            loading: bucket.loading,
            error: bucket.error,
            onTrigger: () => unawaited(_loadBucketPage(bucket)),
            onRetry: () => unawaited(_loadBucketPage(bucket, manual: true)),
          )
        : null;
    return [
      _groupHeaderSliver(
        context,
        label: label,
        count: bucket.totalCount,
        open: open,
        onToggle: () {
          final nextOpen = !open;
          setState(() {
            _open[label] = nextOpen;
            if (nextOpen) bucket.userOpened = true;
          });
          if (nextOpen &&
              bucket.sessions.isEmpty &&
              bucket.hasMore &&
              !bucket.loading) {
            unawaited(_loadBucketPage(bucket));
          }
        },
      ),
      if (open && (bucket.sessions.isNotEmpty || sentinel != null))
        _pagedSectionSliver(
          context,
          sessions: bucket.sessions,
          now: now,
          sentinel: sentinel,
        ),
    ];
  }

  List<Widget> _pagedFolderGroup(
    BuildContext context,
    _FolderGroupState group,
    bool first,
    DateTime now,
  ) {
    final open = _open[group.label] ?? first;
    final showSentinel =
        open && (group.hasMore || group.loading || group.error != null);
    final sentinel = showSentinel
        ? _LoadMoreSentinel(
            key: ValueKey('fg-$_seq-${group.label}'),
            loading: group.loading,
            error: group.error,
            onTrigger: () => unawaited(
              _loadFolderGroupPage(group, initial: !group.dedicatedLoaded),
            ),
            onRetry: () => unawaited(
              _loadFolderGroupPage(
                group,
                initial: !group.dedicatedLoaded,
                manual: true,
              ),
            ),
          )
        : null;
    return [
      _groupHeaderSliver(
        context,
        label: group.label,
        count: group.totalCount,
        open: open,
        onToggle: () {
          final nextOpen = !open;
          setState(() => _open[group.label] = nextOpen);
          if (nextOpen &&
              !group.dedicatedLoaded &&
              group.sessions.length < group.totalCount &&
              !group.loading) {
            unawaited(_loadFolderGroupPage(group, initial: true));
          }
        },
      ),
      if (open && (group.sessions.isNotEmpty || sentinel != null))
        _pagedSectionSliver(
          context,
          sessions: group.sessions,
          now: now,
          sentinel: sentinel,
        ),
    ];
  }

  Widget _groupHeaderSliver(
    BuildContext context, {
    required String label,
    required int count,
    required bool open,
    required VoidCallback onToggle,
  }) {
    final c = PosseColors.of(context);
    return SliverPadding(
      padding: EdgeInsets.fromLTRB(16, 0, 16, open ? 0 : 12),
      sliver: SliverToBoxAdapter(
        child: InkWell(
          borderRadius: BorderRadius.circular(Rd.button),
          onTap: onToggle,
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
                  '$count',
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
    );
  }

  /// 一组（旧端全量或项目详情页）：可点的组名（条数和箭头），展开时下面是卡片。
  List<Widget> _group(
    BuildContext context,
    String label,
    List<HistorySession> list,
    bool first,
    DateTime now,
  ) {
    final open = _open[label] ?? first;
    return [
      _groupHeaderSliver(
        context,
        label: label,
        count: list.length,
        open: open,
        onToggle: () => setState(() => _open[label] = !open),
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

/// 分组/列表尾部的独立哨兵尾行：进入视口即自动续拉该组下一页（同时支持多展开组与不满一屏视口），失败时可点重试。
class _LoadMoreSentinel extends StatefulWidget {
  const _LoadMoreSentinel({
    super.key,
    required this.loading,
    required this.error,
    required this.onTrigger,
    required this.onRetry,
  });

  final bool loading;
  final String? error;
  final VoidCallback onTrigger;
  final VoidCallback onRetry;

  @override
  State<_LoadMoreSentinel> createState() => _LoadMoreSentinelState();
}

class _LoadMoreSentinelState extends State<_LoadMoreSentinel> {
  var _triggered = false;
  var _checkScheduled = false;
  ScrollPosition? _position;

  @override
  void initState() {
    super.initState();
    _scheduleCheck();
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final nextPos = Scrollable.maybeOf(context)?.position;
    if (!identical(_position, nextPos)) {
      _position?.removeListener(_onScroll);
      _position = nextPos;
      _position?.addListener(_onScroll);
    }
  }

  @override
  void didUpdateWidget(_LoadMoreSentinel oldWidget) {
    super.didUpdateWidget(oldWidget);
    final finishedLoad =
        oldWidget.loading && !widget.loading && widget.error == null;
    final clearedError =
        oldWidget.error != null && widget.error == null && !widget.loading;
    if (finishedLoad || clearedError) {
      _triggered = false;
      _scheduleCheck();
    }
  }

  @override
  void dispose() {
    _position?.removeListener(_onScroll);
    _position = null;
    super.dispose();
  }

  void _onScroll() {
    if (_triggered || widget.loading || widget.error != null) return;
    _checkVisibilityAndTrigger();
  }

  void _scheduleCheck() {
    if (_checkScheduled || _triggered || widget.loading || widget.error != null) {
      return;
    }
    _checkScheduled = true;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      _checkScheduled = false;
      _checkVisibilityAndTrigger();
    });
  }

  bool _isNearViewport() {
    final pos = _position ?? Scrollable.maybeOf(context)?.position;
    if (pos == null || !pos.hasViewportDimension || !pos.hasPixels) {
      return true;
    }
    final ro = context.findRenderObject();
    if (ro == null || !ro.attached) return false;
    final viewport = RenderAbstractViewport.maybeOf(ro);
    if (viewport == null) return true;
    final reveal = viewport.getOffsetToReveal(ro, 0.0).offset;
    return reveal <= pos.pixels + pos.viewportDimension + _historyPrefetchExtent;
  }

  void _checkVisibilityAndTrigger() {
    if (!mounted || _triggered || widget.loading || widget.error != null) {
      return;
    }
    if (!_isNearViewport()) return;
    _triggered = true;
    widget.onTrigger();
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    if (widget.error != null) {
      return Padding(
        padding: const EdgeInsets.fromLTRB(16, 4, 16, 12),
        child: InkWell(
          borderRadius: BorderRadius.circular(Rd.button),
          onTap: widget.onRetry,
          child: Padding(
            padding: const EdgeInsets.symmetric(vertical: 8, horizontal: 8),
            child: Row(
              mainAxisAlignment: MainAxisAlignment.center,
              children: [
                Flexible(
                  child: Text(
                    widget.error!,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(fontSize: Fs.small, color: c.muted),
                  ),
                ),
                const SizedBox(width: 8),
                Text(
                  context.l10n.commonRetry,
                  style: TextStyle(
                    fontSize: Fs.small,
                    fontWeight: Fw.medium,
                    color: c.accent,
                  ),
                ),
              ],
            ),
          ),
        ),
      );
    }
    return Padding(
      padding: const EdgeInsets.fromLTRB(16, 6, 16, 14),
      child: Center(
        child: widget.loading
            ? const SizedBox(
                width: 16,
                height: 16,
                child: CircularProgressIndicator(strokeWidth: 2),
              )
            : InkWell(
                borderRadius: BorderRadius.circular(Rd.button),
                onTap: widget.onRetry,
                child: Padding(
                  padding: const EdgeInsets.symmetric(
                    vertical: 6,
                    horizontal: 10,
                  ),
                  child: Text(
                    context.l10n.commonLoading,
                    style: TextStyle(fontSize: Fs.small, color: c.faint),
                  ),
                ),
              ),
      ),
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
    unawaited(_loadOfflineContext());
  }

  late final ChatImageCache _imageCache = ChatImageCache(
    () => widget.model.rpc,
  );
  ChatContextBreakdown? _contextBreakdown;

  bool get _canReadContext =>
      widget.session.id.isNotEmpty &&
      const {
        'claude',
        'codex',
        'antigravity',
        'opencode',
        'grok',
      }.contains(widget.session.agent);

  Future<void> _loadOfflineContext() async {
    final rpc = widget.model.rpc;
    if (rpc == null || !_canReadContext) return;
    final s = widget.session;
    try {
      final bd = await readChatContextWithFallback(
        rpc,
        allowExtras:
            widget.model.hostStatus == null || widget.model.supportsChatExtras,
        agent: s.agent,
        sessionId: s.id,
        transcriptPath: s.path.isNotEmpty ? s.path : null,
      );
      if (mounted && bd != null && bd.known) {
        setState(() => _contextBreakdown = bd);
      }
    } catch (_) {
      // 历史上下文明细为只读附加信息，老常驻进程或离线时静默省略。
    }
  }

  Future<void> _openOfflineContextSheet() async {
    final s = widget.session;
    if (!_canReadContext) return;
    await showChatContextBreakdownSheet(
      context,
      model: widget.model,
      agent: s.agent,
      sessionId: s.id,
      transcriptPath: s.path.isNotEmpty ? s.path : null,
      initial: _contextBreakdown,
    );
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
          if (_canReadContext && widget.model.rpc != null)
            Center(
              child: ContextGaugeButton(
                percent: _contextBreakdown?.known == true
                    ? _contextBreakdown!.percent
                    : null,
                usedTokens: _contextBreakdown?.known == true
                    ? _contextBreakdown!.totalTokens
                    : 0,
                onTap: () => unawaited(_openOfflineContextSheet()),
              ),
            ),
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
            MessageBubble(
              message: message,
              blocks: rest,
              agent: agent,
              imageCache: _imageCache,
              sessionId: widget.session.id,
              onTapTaskId: (id) =>
                  unawaited(openTaskById(context, widget.model, id)),
            ),
        ],
      );
    }
    return MessageBubble(
      message: message,
      blocks: entry.blocks,
      agent: agent,
      imageCache: _imageCache,
      sessionId: widget.session.id,
      onTapTaskId: (id) => unawaited(openTaskById(context, widget.model, id)),
    );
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
