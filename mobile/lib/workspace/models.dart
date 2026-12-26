import '../ui/widgets.dart';

const chatAgents = {'claude', 'codex', 'grok', 'antigravity', 'opencode'};

class WorktreeRow {
  const WorktreeRow({
    required this.id,
    required this.repo,
    required this.name,
    required this.path,
    required this.branch,
    required this.live,
    this.terminals = 0,
    this.isMain = false,
    this.isWorktree = false,
    this.isChat = false,
    this.lastActivityAt = 0,
    this.iconText = '',
    this.iconImage = '',
    this.iconAvatar = '',
  });

  final String id;
  final String repo;
  final String name;
  final String path;
  final String branch;
  final int live;

  /// 列得出来的终端数：在跑的加上一个常驻进程留下还没恢复的。旧常驻进程不给，和 [live] 一样。
  final int terminals;
  final bool isMain;

  /// git worktree：posse 建的，或从别处加进来的。和桌面一样用分支图标。
  final bool isWorktree;

  /// 草稿目录主工作区：首页置顶单行展示，不显示路径副标题。
  final bool isChat;
  final int lastActivityAt;

  /// 桌面侧栏给项目设的图标：文字/Emoji、图片文件名或内置 Winkfold 头像引用。
  final String iconText;
  final String iconImage;
  final String iconAvatar;

  /// 提取 `<projectId>::<workspaceId>` 中的项目 ID（供默认 Winkfold 头像确定性分配）。
  String get projectId {
    final idx = id.indexOf('::');
    return idx >= 0 ? id.substring(0, idx) : repo;
  }

  /// 剥离 `<projectId>::` 前缀后的原始工作区 ID（供 bot.chat.create / bot.chat.workspace 等接口使用）。
  String get workspaceId {
    final idx = id.indexOf('::');
    return idx >= 0 ? id.substring(idx + 2) : id;
  }
}

class SessionTab {
  const SessionTab({
    required this.worktreeId,
    required this.title,
    required this.terminalId,
    this.customName,
    this.agent,
    this.state,
    this.sessionId,
    this.taskId,
    this.taskTitle,
    this.botId,
    this.scheduleId,
    this.createdAt = 0,
    this.transcriptPath,
    this.toolName,
    this.prompt,
    this.posse,
    this.pinned = false,
    this.parked = false,
    this.lark = false,
    this.coordinatorId,
    this.unlisted = false,
  });

  final String worktreeId;
  final String title;
  final String terminalId;

  /// 用户手动给会话起的自定义名称（仅在用户改过名且未恢复默认时非空，同桌面端 term.Name）。
  final String? customName;
  final String? agent;
  final String? state;
  final String? sessionId;

  /// 关联的任务 ID（同桌面端 taskByWorker，非任务 worker 或旧常驻进程为空）。
  final String? taskId;

  /// 关联任务的原始标题（用于机器人子树保持 手动改名 > 任务标题 > 终端标题 优先级）。
  final String? taskTitle;

  /// 以全局机器人启动的终端归属机器人 ID（旧常驻进程为空）。
  final String? botId;

  /// 若关联任务由定时任务触发，则为对应定时任务 ID（旧常驻进程为空）。
  final String? scheduleId;

  /// 终端创建时间（Unix 毫秒时间戳，用于倒序排序与相对耗时展示）。
  final int createdAt;
  final String? transcriptPath;
  final String? toolName;
  final String? prompt;

  /// 和桌面侧栏一样的状态（starting、tasks、unread、lost、parked 等），旧常驻进程不给。只用来显示，见 [shownStateOf]。
  final String? posse;

  /// 已固定在工作区的 Agent 会话；[parked] 为关闭后保留在列表里的休眠态，点开即恢复；[lark] 为飞书分身绑定终端。
  final bool pinned;
  final bool parked;
  final bool lark;

  /// 派发这个 worker 会话的父终端 ID（与桌面端 coordOf 同源），非 agent 派发或旧常驻进程为空。
  final String? coordinatorId;

  /// 未列入常规工作区会话列表（model.tabs）的后台终端（如未固定的机器人/讨论 worker）：
  /// 不可仅因不在 model.tabs 中就判为已结束，须以终端流结束或 not_found 为准。
  final bool unlisted;

  /// 返回保留原字段但强制更新 [unlisted] 的副本，避免固定后切页丢失后台 worker 标记。
  SessionTab withUnlisted([bool value = true]) {
    if (unlisted == value) return this;
    return SessionTab(
      worktreeId: worktreeId,
      title: title,
      terminalId: terminalId,
      customName: customName,
      agent: agent,
      state: state,
      sessionId: sessionId,
      taskId: taskId,
      taskTitle: taskTitle,
      botId: botId,
      scheduleId: scheduleId,
      createdAt: createdAt,
      transcriptPath: transcriptPath,
      toolName: toolName,
      prompt: prompt,
      posse: posse,
      pinned: pinned,
      parked: parked,
      lark: lark,
      coordinatorId: coordinatorId,
      unlisted: value,
    );
  }

  /// 首页和会话顶栏画的状态。
  AgentState get shown => shownStateOf(state, posse);

  bool get eligible =>
      !parked &&
      posse != 'lost' &&
      agent != null &&
      chatAgents.contains(agent) &&
      (sessionId?.isNotEmpty ?? false);
}

WorktreeRow? parseWorktree(Object? item) {
  if (item is! Map) return null;
  final id = item['worktreeId'];
  if (id is! String || id.isEmpty) return null;
  return WorktreeRow(
    id: id,
    repo: item['repo'] as String? ?? '',
    name: item['displayName'] as String? ?? id,
    path: item['path'] as String? ?? '',
    branch: item['branch'] as String? ?? '',
    live: item['liveTerminalCount'] is num
        ? (item['liveTerminalCount'] as num).toInt()
        : 0,
    terminals: switch (item['posseTerminalCount'] ?? item['liveTerminalCount']) {
      final num n => n.toInt(),
      _ => 0,
    },
    isMain: item['isMainWorktree'] == true,
    // 旧常驻进程不报，按有没有分支猜
    isWorktree: item['isWorktree'] is bool
        ? item['isWorktree'] as bool
        : item['isMainWorktree'] != true &&
              (item['branch'] as String? ?? '').isNotEmpty,
    isChat: item['isChat'] == true,
    lastActivityAt: item['lastActivityAt'] is num
        ? (item['lastActivityAt'] as num).toInt()
        : 0,
    iconText: switch (item['repoIcon']) {
      {'text': final String text} => text,
      _ => '',
    },
    iconImage: switch (item['repoIcon']) {
      {'image': final String image} => image,
      _ => '',
    },
    iconAvatar: switch (item['repoIcon']) {
      {'avatar': final String avatar} => avatar,
      _ => '',
    },
  );
}

List<WorktreeRow> parseWorktrees(Object? raw) {
  if (raw is! List) return const [];
  final out = <WorktreeRow>[];
  for (final item in raw) {
    final row = parseWorktree(item);
    if (row != null) out.add(row);
  }
  return out;
}

List<SessionTab> parseTabs(String worktreeId, Object? raw) {
  if (raw is! List) return const [];
  final out = <SessionTab>[];
  for (final item in raw) {
    if (item is! Map || item['type'] != 'terminal') continue;
    final terminal = item['terminal'];
    if (terminal is! String || terminal.isEmpty) continue;
    final status = item['agentStatus'];
    final agent =
        item['launchAgent'] as String? ??
        (status is Map ? status['agentType'] as String? : null);
    String? sessionId;
    String? transcriptPath;
    String? toolName;
    String? prompt;
    String? state;
    if (status is Map) {
      state = status['state'] as String?;
      toolName = status['toolName'] as String?;
      prompt = status['interactivePrompt'] as String?;
      final provider = status['providerSession'];
      if (provider is Map) {
        sessionId = provider['id'] as String?;
        transcriptPath = provider['transcriptPath'] as String?;
      }
    }
    sessionId ??= item['sessionId'] as String?;
    sessionId ??= item['lostSessionId'] as String?;
    final customName = switch (item['customName']) {
      final String s when s.isNotEmpty => s,
      _ => null,
    };
    final taskId = switch (item['taskId']) {
      final String s when s.isNotEmpty => s,
      _ => null,
    };
    final taskTitle = switch (item['taskTitle']) {
      final String s when s.isNotEmpty => s,
      _ => null,
    };
    final botId = switch (item['botId']) {
      final String s when s.isNotEmpty => s,
      _ => null,
    };
    final scheduleId = switch (item['scheduleId']) {
      final String s when s.isNotEmpty => s,
      _ => null,
    };
    final createdAt = switch (item['createdAt']) {
      final num n => n.toInt(),
      _ => 0,
    };
    out.add(
      SessionTab(
        worktreeId: worktreeId,
        title: item['title'] as String? ?? agent ?? 'shell',
        terminalId: terminal,
        customName: customName,
        agent: agent,
        state: state,
        sessionId: sessionId,
        taskId: taskId,
        taskTitle: taskTitle,
        botId: botId,
        scheduleId: scheduleId,
        createdAt: createdAt,
        transcriptPath: transcriptPath,
        toolName: toolName,
        prompt: prompt,
        posse: item['posseStatus'] as String?,
        pinned: item['pinned'] == true,
        parked: item['parked'] == true || item['posseStatus'] == 'parked',
        lark: item['lark'] == true,
        coordinatorId: switch (item['coordinatorId']) {
          final String id when id.isNotEmpty => id,
          _ => null,
        },
      ),
    );
  }
  return out;
}

/// 订阅帧里的标签。end、error，或帧里没有 tabs 时返回 null，调用方保留当前列表。
List<SessionTab>? tabsFromFrame(String worktreeId, Map<String, Object?> frame) {
  final type = frame['type'];
  if (type == 'end' || type == 'error') return null;
  if (frame['tabs'] is! List) return null;
  return parseTabs(worktreeId, frame['tabs']);
}

