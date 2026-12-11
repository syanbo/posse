import 'package:flutter/widgets.dart';

import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'models.dart';

/// 首页树形会话列表里的单行渲染数据。
class SessionTreeEntry {
  const SessionTreeEntry({
    required this.tab,
    required this.depth,
    required this.ancestorMore,
    required this.hasVisibleChildren,
    this.totalDescendants = 0,
    this.waitingDescendants = 0,
    this.remoteLabel,
    this.fromProjectLabel,
    this.whereLabel,
    this.isShadow = false,
  });

  final SessionTab tab;

  /// 树深度：0 为顶层会话，1 为一层子会话，2+ 视觉缩进封顶在 2 层防窄屏挤压。
  final int depth;

  /// 长度等于 [depth]：第 k 项为 true 表示第 k 层祖先在本行下方仍有后续兄弟，需画贯通竖线。
  final List<bool> ancestorMore;

  /// 正下方紧邻可见子节点时为 true，从本行 AgentTile 底部中线向下垂出连接干线。
  final bool hasVisibleChildren;

  /// 仅顶层/派发方节点使用：其整棵子树下的关联子会话总数（含跨工作区影子行）。
  final int totalDescendants;

  /// 子树下处于待处理状态的子会话数量，用于折叠胶囊琥珀告警。
  final int waitingDescendants;

  /// 跨 worktree 或跨项目影子行显示在副标题行首的紧凑定位标签。
  final String? remoteLabel;

  /// 跨项目保留原位入口时，在副标题行首标注来源项目。
  final String? fromProjectLabel;

  /// 「运行中」视图下主会话或同区节点的项目/工作区归属前缀。
  final String? whereLabel;

  /// 是否为挂在别的工作区派发方下面的影子行。
  final bool isShadow;
}

/// 首页里一棵完整的顶层会话树（供拖拽排序与整组渲染）。
class SessionTreeGroup {
  const SessionTreeGroup({
    required this.root,
    required this.entries,
    required this.totalDescendants,
    required this.waitingDescendants,
  });

  final SessionTab root;
  final List<SessionTreeEntry> entries;
  final int totalDescendants;
  final int waitingDescendants;
}

/// 单个工作区经派发关系建树后的展示结果。
class WorkspaceTreeResult {
  const WorkspaceTreeResult({
    required this.groups,
    required this.absorbedCount,
  });

  final List<SessionTreeGroup> groups;

  /// 本工作区中有多少个活跃子会话已作为影子行归入同项目其他工作区的派发树。
  final int absorbedCount;

  bool get hasAnyTree => groups.any((g) => g.totalDescendants > 0);
}

/// 「运行中」视图按派发树聚合排序后的结果。
class RunningTreeResult {
  const RunningTreeResult({required this.rootOrder, required this.groups});

  final List<String> rootOrder;
  final List<SessionTreeGroup> groups;
}

class _IndexedSession {
  const _IndexedSession({
    required this.tab,
    required this.worktree,
    required this.projectKey,
    required this.projectTitle,
    required this.where,
  });

  final SessionTab tab;
  final WorktreeRow worktree;
  final String projectKey;
  final String projectTitle;
  final String where;
}

/// 首页全局派发关系索引：与桌面端 `workerlines.go` 同源，支持同工作区嵌套、
/// 同项目跨 worktree 影子行收纳、跨项目影子行 + 原位来源提示，以及「运行中」整树聚合。
class HomeSessionIndex {
  HomeSessionIndex({
    required List<WorktreeRow> worktrees,
    required Map<String, List<SessionTab>> orderedTabs,
    required String draftsLabel,
    required String mainLabel,
  }) : _orderedTabs = orderedTabs,
       _mainLabel = mainLabel {
    final byProject = <String, List<WorktreeRow>>{};
    for (final row in worktrees) {
      final key = _projectKeyOf(row);
      (byProject[key] ??= []).add(row);
    }

    // 1. 按首页展示顺序收集全部非休眠终端，建立 ID 索引
    for (final row in worktrees) {
      final key = _projectKeyOf(row);
      final projRows = byProject[key]!;
      final projTitle = projRows.any((r) => r.isChat)
          ? draftsLabel
          : (row.repo.isEmpty ? row.name : row.repo);
      final where = projRows.length == 1
          ? projTitle
          : '$projTitle · ${row.isMain ? mainLabel : row.name}';
      final tabs = orderedTabs[row.id] ?? const <SessionTab>[];
      for (final tab in tabs) {
        if (tab.parked) continue;
        final item = _IndexedSession(
          tab: tab,
          worktree: row,
          projectKey: key,
          projectTitle: projTitle,
          where: where,
        );
        _byId[tab.terminalId] = item;
        _orderedAll.add(item);
      }
    }

    // 2. 校验父子关系（过滤无效派发方、休眠方与环引用），同工作区优先于跨工作区影子
    final localChildren = <String, List<_IndexedSession>>{};
    final remoteChildren = <String, List<_IndexedSession>>{};
    for (final item in _orderedAll) {
      final coord = item.tab.coordinatorId;
      if (coord == null || coord.isEmpty || coord == item.tab.terminalId) {
        continue;
      }
      final parent = _byId[coord];
      if (parent == null || _wouldCycle(item.tab.terminalId, coord)) continue;
      _parentOf[item.tab.terminalId] = coord;
      if (parent.worktree.id == item.worktree.id) {
        (localChildren[coord] ??= []).add(item);
      } else {
        (remoteChildren[coord] ??= []).add(item);
        if (parent.projectKey == item.projectKey) {
          _absorbedSameProject.add(item.tab.terminalId);
        } else {
          _fromCrossProject[item.tab.terminalId] = parent.projectTitle;
        }
      }
    }
    for (final id in {...localChildren.keys, ...remoteChildren.keys}) {
      _childrenOf[id] = [
        ...?localChildren[id],
        ...?remoteChildren[id],
      ];
    }
  }

  final Map<String, List<SessionTab>> _orderedTabs;
  final String _mainLabel;
  final Map<String, _IndexedSession> _byId = {};
  final List<_IndexedSession> _orderedAll = [];
  final Map<String, String> _parentOf = {};
  final Map<String, List<_IndexedSession>> _childrenOf = {};
  final Set<String> _absorbedSameProject = {};
  final Map<String, String> _fromCrossProject = {};

  static String _projectKeyOf(WorktreeRow row) =>
      row.isChat ? '__drafts__' : (row.repo.isEmpty ? row.id : row.repo);

  bool _wouldCycle(String childId, String candidateParentId) {
    var cur = candidateParentId;
    final seen = <String>{childId};
    while (true) {
      if (!seen.add(cur)) return true;
      final next = _parentOf[cur];
      if (next == null) return false;
      cur = next;
    }
  }

  /// 构建单个工作区在「项目」视图中的树形分组。
  WorkspaceTreeResult buildWorkspace(
    WorktreeRow row, {
    required bool Function(String terminalId) isCollapsed,
    required AgentState Function(SessionTab tab) stateOf,
  }) {
    final tabs = _orderedTabs[row.id] ?? const <SessionTab>[];
    final groups = <SessionTreeGroup>[];
    var absorbed = 0;

    for (final tab in tabs) {
      if (tab.parked) {
        groups.add(
          SessionTreeGroup(
            root: tab,
            entries: [
              SessionTreeEntry(
                tab: tab,
                depth: 0,
                ancestorMore: const [],
                hasVisibleChildren: false,
              ),
            ],
            totalDescendants: 0,
            waitingDescendants: 0,
          ),
        );
        continue;
      }
      final parentId = _parentOf[tab.terminalId];
      if (parentId != null) {
        final parent = _byId[parentId]!;
        // 同工作区子会话：直接挂在父会话下，不作为顶层重复出现
        if (parent.worktree.id == row.id) continue;
        // 同项目跨 worktree 子会话：已作为影子行归入上方派发方，不在原 worktree 重复堆叠
        if (_absorbedSameProject.contains(tab.terminalId)) {
          absorbed++;
          continue;
        }
      }

      groups.add(
        _buildGroup(
          root: tab,
          rootWorktree: row,
          runningMode: false,
          isCollapsed: isCollapsed,
          stateOf: stateOf,
          fromProjectLabel: _fromCrossProject[tab.terminalId],
        ),
      );
    }

    return WorkspaceTreeResult(groups: groups, absorbedCount: absorbed);
  }

  /// 构建「运行中」视图：仅含非休眠 Agent 会话，按整棵派发树最高紧急度稳定排序。
  RunningTreeResult buildRunning({
    required List<String>? prevRootOrder,
    required bool stale,
    required bool Function(String terminalId) isCollapsed,
    required AgentState Function(SessionTab tab) stateOf,
    required int Function(AgentState state) rankOf,
    required List<String> Function(
      List<String>? prev,
      List<String> natural,
      int Function(String id) rank,
    )
    orderUpdater,
  }) {
    bool isRunningAgent(_IndexedSession s) =>
        s.tab.agent != null && !s.tab.parked;

    // 收集所有活跃 Agent 节点，并找出它们的根（派发方不是活跃 Agent 时自身为根）
    final runningIds = <String>{
      for (final item in _orderedAll)
        if (isRunningAgent(item)) item.tab.terminalId,
    };
    final naturalRoots = <String>[];
    for (final item in _orderedAll) {
      if (!runningIds.contains(item.tab.terminalId)) continue;
      final parentId = _parentOf[item.tab.terminalId];
      if (parentId != null && runningIds.contains(parentId)) continue;
      naturalRoots.add(item.tab.terminalId);
    }

    int groupMaxRank(String rootId) {
      var best = rankOf(stateOf(_byId[rootId]!.tab));
      final visited = <String>{rootId};
      void walk(String id) {
        for (final child in _childrenOf[id] ?? const <_IndexedSession>[]) {
          if (!runningIds.contains(child.tab.terminalId)) continue;
          if (!visited.add(child.tab.terminalId)) continue;
          final r = rankOf(stateOf(child.tab));
          if (r > best) best = r;
          walk(child.tab.terminalId);
        }
      }

      walk(rootId);
      return best;
    }

    final rootOrder = stale && prevRootOrder == null
        ? naturalRoots
        : orderUpdater(prevRootOrder, naturalRoots, groupMaxRank);

    final groups = <SessionTreeGroup>[];
    for (final id in rootOrder) {
      final item = _byId[id];
      if (item == null) continue;
      groups.add(
        _buildGroup(
          root: item.tab,
          rootWorktree: item.worktree,
          runningMode: true,
          runningFilter: runningIds,
          isCollapsed: isCollapsed,
          stateOf: stateOf,
          whereLabel: item.where,
        ),
      );
    }
    return RunningTreeResult(rootOrder: rootOrder, groups: groups);
  }

  SessionTreeGroup _buildGroup({
    required SessionTab root,
    required WorktreeRow rootWorktree,
    required bool runningMode,
    Set<String>? runningFilter,
    required bool Function(String terminalId) isCollapsed,
    required AgentState Function(SessionTab tab) stateOf,
    String? fromProjectLabel,
    String? whereLabel,
  }) {
    List<_IndexedSession> visibleChildrenOf(String id) {
      final raw = _childrenOf[id] ?? const <_IndexedSession>[];
      if (runningFilter == null) return raw;
      return raw
          .where((c) => runningFilter.contains(c.tab.terminalId))
          .toList();
    }

    // 统计整棵子树后代数与待处理数（不因折叠而归零）
    var total = 0;
    var waiting = 0;
    final countSeen = <String>{root.terminalId};
    void countWalk(String id) {
      for (final child in visibleChildrenOf(id)) {
        if (!countSeen.add(child.tab.terminalId)) continue;
        total++;
        if (stateOf(child.tab) == AgentState.waiting) waiting++;
        countWalk(child.tab.terminalId);
      }
    }

    countWalk(root.terminalId);

    final collapsed = total > 0 && isCollapsed(root.terminalId);
    final rootChildren = collapsed
        ? const <_IndexedSession>[]
        : visibleChildrenOf(root.terminalId);

    final entries = <SessionTreeEntry>[
      SessionTreeEntry(
        tab: root,
        depth: 0,
        ancestorMore: const [],
        hasVisibleChildren: rootChildren.isNotEmpty,
        totalDescendants: total,
        waitingDescendants: waiting,
        fromProjectLabel: fromProjectLabel,
        whereLabel: whereLabel,
      ),
    ];

    if (!collapsed) {
      final walkSeen = <String>{root.terminalId};
      void emitChildren(
        String parentId,
        WorktreeRow parentWorktree,
        int depth,
        List<bool> prefixMore,
      ) {
        final kids = visibleChildrenOf(
          parentId,
        ).where((c) => !walkSeen.contains(c.tab.terminalId)).toList();
        for (var i = 0; i < kids.length; i++) {
          final child = kids[i];
          walkSeen.add(child.tab.terminalId);
          final hasMoreSibling = i < kids.length - 1;
          final nextKids = visibleChildrenOf(
            child.tab.terminalId,
          ).where((c) => !walkSeen.contains(c.tab.terminalId)).toList();
          final isCrossWorktree = child.worktree.id != rootWorktree.id;
          final remoteLabel = isCrossWorktree
              ? _remoteTagFor(rootWorktree, child)
              : null;
          entries.add(
            SessionTreeEntry(
              tab: child.tab,
              depth: depth,
              ancestorMore: [...prefixMore, hasMoreSibling],
              hasVisibleChildren: nextKids.isNotEmpty,
              remoteLabel: remoteLabel,
              isShadow: !runningMode && isCrossWorktree,
            ),
          );
          if (nextKids.isNotEmpty) {
            emitChildren(
              child.tab.terminalId,
              child.worktree,
              depth + 1,
              [...prefixMore, hasMoreSibling],
            );
          }
        }
      }

      emitChildren(root.terminalId, rootWorktree, 1, const []);
    }

    return SessionTreeGroup(
      root: root,
      entries: entries,
      totalDescendants: total,
      waitingDescendants: waiting,
    );
  }

  String _remoteTagFor(WorktreeRow rootWorktree, _IndexedSession child) {
    final sameProj = _projectKeyOf(rootWorktree) == child.projectKey;
    if (sameProj) {
      if (child.worktree.isMain) return _mainLabel;
      return child.worktree.branch.isNotEmpty
          ? child.worktree.branch
          : child.worktree.name;
    }
    return child.projectTitle;
  }
}

/// 树形缩进几何常量（精修版 1B 宽敞比例）：
/// 有派发树时 baseIndent = 0（顶层左起 14px，1 层 +26px，2 层及以上封顶 +50px），
/// 保证圆弧与平直横线比例舒展（各留 ~5px 直线段），同时窄屏下完整展示标题。
abstract final class SessionTreeMetrics {
  static const double baseLeft = 14.0;
  static const double rootTileSize = 22.0;
  static const double childTileSize = Ic.medium; // 20.0
  static const double step1 = 24.0;
  static const double step2 = 24.0;
  static const double gapBeforeChildIcon = 4.0;
  static const double stemGapBelowParentIcon = 4.0;
  static const double guideWidth = 1.0;
  static const double cornerRadius = 5.0;

  /// 传给 [RowTile.indent] 的值（RowTile 内部左 padding = 14 + indent）。
  static double indentForDepth(int depth, {double baseIndent = 0.0}) =>
      switch (depth) {
        <= 0 => baseIndent,
        1 => baseIndent + step1,
        _ => baseIndent + step1 + step2,
      };

  /// 第 [parentDepth] 层节点图标的水平中心 X，子级树线从此垂下。
  static double guideX(int parentDepth, {double baseIndent = 0.0}) {
    if (parentDepth <= 0) return baseLeft + baseIndent + rootTileSize / 2;
    return baseLeft + baseIndent + step1 + childTileSize / 2;
  }

  /// 第 [depth] 层子行的分支横线终点（停在子 AgentTile 左边留出呼吸间隙）。
  static double branchEnd(int depth, {double baseIndent = 0.0}) =>
      baseLeft +
      indentForDepth(depth, baseIndent: baseIndent) -
      gapBeforeChildIcon;
}

/// 像素级对齐的树形圆角连接线：
/// - 使用不透明实色 + StrokeCap.butt 跨行平齐拼接，杜绝半透明叠色亮斑与接缝小圆结；
/// - 拐角采用标准四分之一圆弧（arcToPoint）接平直横线，过渡干脆顺滑；
/// - 3 层及以上封顶在第 2 层列，避免窄屏标题挤压。
class SessionTreeGuidePainter extends CustomPainter {
  const SessionTreeGuidePainter({
    required this.depth,
    required this.ancestorMore,
    required this.hasVisibleChildren,
    required this.color,
    this.baseIndent = 0.0,
  });

  final int depth;
  final List<bool> ancestorMore;
  final bool hasVisibleChildren;
  final Color color;
  final double baseIndent;

  static double _snap(double v) => (v * 2).roundToDouble() / 2;

  @override
  void paint(Canvas canvas, Size size) {
    final paint = Paint()
      ..color = color
      ..strokeWidth = SessionTreeMetrics.guideWidth
      ..style = PaintingStyle.stroke
      ..strokeCap = StrokeCap.butt
      ..strokeJoin = StrokeJoin.round
      ..isAntiAlias = true;

    final midY = _snap(size.height / 2);
    final tileHalf =
        (depth == 0
            ? SessionTreeMetrics.rootTileSize
            : SessionTreeMetrics.childTileSize) /
        2;

    // 1. 若当前行正下方紧跟子节点，从当前图标底边下方留白处垂出连接干线至行底
    if (hasVisibleChildren && depth <= 1) {
      final stemX = _snap(
        SessionTreeMetrics.guideX(depth, baseIndent: baseIndent),
      );
      final stemTop = _snap(
        (midY + tileHalf + SessionTreeMetrics.stemGapBelowParentIcon).clamp(
          0.0,
          size.height,
        ),
      );
      if (stemTop < size.height) {
        canvas.drawLine(
          Offset(stemX, stemTop),
          Offset(stemX, size.height),
          paint,
        );
      }
    }

    if (depth <= 0) return;

    // 2. 视觉深度封顶到 2 层
    final visualDepth = depth >= 2 ? 2 : 1;

    // 3. 更外层祖先在本行下方仍有兄弟时，画全高贯通竖线
    for (var k = 0; k < visualDepth - 1; k++) {
      if (k < ancestorMore.length && ancestorMore[k]) {
        final x = _snap(SessionTreeMetrics.guideX(k, baseIndent: baseIndent));
        canvas.drawLine(Offset(x, 0), Offset(x, size.height), paint);
      }
    }

    // 4. 当前直接父级连到本行图标前：单路径四分之一圆弧 + 平直横线
    final parentCol = visualDepth - 1;
    final px = _snap(
      SessionTreeMetrics.guideX(parentCol, baseIndent: baseIndent),
    );
    final endX = _snap(
      SessionTreeMetrics.branchEnd(visualDepth, baseIndent: baseIndent),
    );
    final maxR = ((endX - px) * 0.6).clamp(0.0, midY);
    final r = SessionTreeMetrics.cornerRadius.clamp(0.0, maxR);
    final hasMoreSibling = depth - 1 < ancestorMore.length
        ? ancestorMore[depth - 1]
        : false;
    final colContinues =
        hasMoreSibling ||
        (depth > 2 &&
            ancestorMore.length > 1 &&
            ancestorMore.skip(1).any((m) => m));

    if (colContinues) {
      // 中间兄弟：整条贯通竖线 + 从圆弧切点平滑滑出的分支
      canvas.drawLine(Offset(px, 0), Offset(px, size.height), paint);
      final branch = Path()
        ..moveTo(px, (midY - r).clamp(0.0, midY))
        ..arcToPoint(
          Offset(px + r, midY),
          radius: Radius.circular(r),
          clockwise: false,
        )
        ..lineTo(endX, midY);
      canvas.drawPath(branch, paint);
    } else {
      // 末位兄弟：单条连续路径从行顶垂下、四分之一圆弧平滑拐向右侧，无接点断层
      final elbow = Path()
        ..moveTo(px, 0)
        ..lineTo(px, (midY - r).clamp(0.0, midY))
        ..arcToPoint(
          Offset(px + r, midY),
          radius: Radius.circular(r),
          clockwise: false,
        )
        ..lineTo(endX, midY);
      canvas.drawPath(elbow, paint);
    }
  }

  @override
  bool shouldRepaint(SessionTreeGuidePainter old) =>
      old.depth != depth ||
      old.hasVisibleChildren != hasVisibleChildren ||
      old.color != color ||
      old.baseIndent != baseIndent ||
      old.ancestorMore.length != ancestorMore.length ||
      !_listEq(old.ancestorMore, ancestorMore);

  static bool _listEq(List<bool> a, List<bool> b) {
    for (var i = 0; i < a.length; i++) {
      if (a[i] != b[i]) return false;
    }
    return true;
  }
}
