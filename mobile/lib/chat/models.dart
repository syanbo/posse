class ChatBlock {
  const ChatBlock({
    required this.type,
    this.text,
    this.name,
    this.input,
    this.callId,
    this.output,
    this.isError = false,
    this.path,
    this.url,
    this.imageRef,
  });

  final String type;
  final String? text;
  final String? name;
  final Object? input;
  final String? callId;
  final String? output;
  final bool isError;
  final String? path;
  final String? url;

  /// 宿主机签发的安全图片句柄（posse.chatExtras.v1），经 session.chat.image 拉取缩略图与大图。
  final String? imageRef;

  factory ChatBlock.fromJson(Map<String, Object?> json) {
    return ChatBlock(
      type: json['type'] as String? ?? 'text',
      text: json['text'] as String?,
      name: json['name'] as String?,
      input: json['input'],
      callId: json['callId'] as String?,
      output: json['output'] as String?,
      isError: json['isError'] == true,
      path: json['path'] as String?,
      url: json['url'] as String?,
      imageRef: json['imageRef'] as String?,
    );
  }
}

class ChatMessage {
  const ChatMessage({
    required this.id,
    required this.role,
    required this.blocks,
    required this.timestamp,
    required this.source,
    this.transcriptOffset,
  });

  final String id;
  final String role;
  final List<ChatBlock> blocks;
  final int? timestamp;
  final String source;
  final int? transcriptOffset;

  String get text => blocks
      .where((block) => block.type == 'text')
      .map((block) => block.text ?? '')
      .join('\n');

  factory ChatMessage.fromJson(Map<String, Object?> json) {
    final blocks = <ChatBlock>[];
    final raw = json['blocks'];
    if (raw is List) {
      for (final block in raw) {
        if (block is Map) {
          blocks.add(ChatBlock.fromJson(block.cast<String, Object?>()));
        }
      }
    }
    return ChatMessage(
      id: json['id'] as String? ?? '',
      role: json['role'] as String? ?? 'assistant',
      blocks: blocks,
      timestamp: json['timestamp'] is num
          ? (json['timestamp'] as num).toInt()
          : null,
      source: json['source'] as String? ?? 'transcript',
      transcriptOffset: json['transcriptOffset'] is num
          ? (json['transcriptOffset'] as num).toInt()
          : null,
    );
  }
}

List<ChatMessage> parseMessages(Object? raw) {
  if (raw is! List) return const [];
  final out = <ChatMessage>[];
  for (final item in raw) {
    if (item is! Map) continue;
    final message = ChatMessage.fromJson(item.cast<String, Object?>());
    if (message.id.isNotEmpty) out.add(message);
  }
  return out;
}

const sourcePriority = {'transcript': 3, 'hook': 2, 'scrape': 1};

int sourceRank(String source) => sourcePriority[source] ?? 0;

String semanticRowId(ChatMessage message) {
  const suffix = ':reasoning';
  if (message.role == 'reasoning' && message.id.endsWith(suffix)) {
    return message.id.substring(0, message.id.length - suffix.length);
  }
  return message.id;
}

bool shareTranscriptRow(ChatMessage first, ChatMessage second) {
  if (first.transcriptOffset != null && second.transcriptOffset != null) {
    return first.transcriptOffset == second.transcriptOffset;
  }
  return first.role == 'reasoning' &&
      second.role == 'assistant' &&
      semanticRowId(first) == second.id;
}

/// 活跃会话排队消息的附件元数据（仅含脱敏名称与服务端签发的 HMAC 句柄，绝不含宿主机路径）。
class ChatQueueAttachment {
  const ChatQueueAttachment({
    required this.name,
    required this.isImage,
    required this.handle,
    required this.imageRef,
  });

  final String name;
  final bool isImage;
  final String handle;
  final String imageRef;

  /// 用于召回免重传的规范句柄（优先 handle，兼容旧字段 imageRef）。
  String get effectiveHandle => handle.isNotEmpty ? handle : imageRef;

  factory ChatQueueAttachment.fromJson(Map<String, Object?> json) {
    final handle = (json['handle'] as String? ?? '').trim();
    final imageRef = (json['imageRef'] as String? ?? '').trim();
    return ChatQueueAttachment(
      name: (json['name'] as String? ?? '').trim(),
      isImage: json['isImage'] == true,
      handle: handle.isNotEmpty ? handle : imageRef,
      imageRef: imageRef,
    );
  }
}

/// 活跃会话单条排队消息。
class ChatQueueItem {
  const ChatQueueItem({
    required this.id,
    required this.caption,
    required this.rawText,
    required this.cites,
    required this.attachments,
    required this.createdAtMs,
  });

  final String id;
  final String caption;
  final String rawText;
  final List<String> cites;
  final List<ChatQueueAttachment> attachments;
  final int createdAtMs;

  factory ChatQueueItem.fromJson(Map<String, Object?> json) {
    final rawCites = json['cites'];
    final rawAtts = json['attachments'];
    return ChatQueueItem(
      id: (json['id'] as String? ?? '').trim(),
      caption: (json['caption'] as String? ?? '').trim(),
      rawText: json['rawText'] as String? ?? '',
      cites: rawCites is List
          ? [for (final c in rawCites) if (c is String) c]
          : const [],
      attachments: rawAtts is List
          ? [
              for (final a in rawAtts)
                if (a is Map)
                  ChatQueueAttachment.fromJson(a.cast<String, Object?>()),
            ]
          : const [],
      createdAtMs: (json['createdAtMs'] as num?)?.toInt() ?? 0,
    );
  }
}

/// 活跃会话预发送队列快照（来自 queue 流帧或 session.chat.queue.* 响应）。
class ChatQueueState {
  const ChatQueueState({
    this.terminal = '',
    this.paused = false,
    this.pauseReason = '',
    this.pauseError = '',
    this.pauseErrorText = '',
    this.items = const [],
  });

  final String terminal;
  final bool paused;
  final String pauseReason;
  final String pauseError;
  final String pauseErrorText;
  final List<ChatQueueItem> items;

  String get displayPauseError =>
      pauseErrorText.isNotEmpty ? pauseErrorText : pauseError;

  factory ChatQueueState.fromJson(Map<String, Object?> json) {
    final rawItems = json['items'];
    return ChatQueueState(
      terminal: (json['terminal'] as String? ?? '').trim(),
      paused: json['paused'] == true,
      pauseReason: (json['pauseReason'] as String? ?? '').trim(),
      pauseError: (json['pauseError'] as String? ?? '').trim(),
      pauseErrorText: (json['pauseErrorText'] as String? ?? '').trim(),
      items: rawItems is List
          ? [
              for (final item in rawItems)
                if (item is Map)
                  ChatQueueItem.fromJson(item.cast<String, Object?>()),
            ]
          : const [],
    );
  }
}

/// 单个后台任务或多级派发树节点（绝不含宿主机 report 绝对路径）。
class ChatTaskItem {
  const ChatTaskItem({
    required this.id,
    required this.kind,
    required this.status,
    this.command = '',
    this.description = '',
    this.terminalId = '',
    this.parentId = '',
    this.depth = 0,
    this.agent = '',
    this.summary = '',
    this.hasReport = false,
    this.startedAtMs = 0,
    this.endedAtMs = 0,
    this.exitCode,
  });

  final String id;
  final String kind;
  final String status;
  final String command;
  final String description;
  final String terminalId;
  final String parentId;
  final int depth;
  final String agent;
  final String summary;
  final bool hasReport;
  final int startedAtMs;
  final int endedAtMs;
  final int? exitCode;

  bool get isRunning => status == 'running';
  bool get isFailed => status == 'failed';

  factory ChatTaskItem.fromJson(Map<String, Object?> json) {
    return ChatTaskItem(
      id: (json['id'] as String? ?? '').trim(),
      kind: (json['kind'] as String? ?? 'unknown').trim(),
      status: (json['status'] as String? ?? '').trim(),
      command: (json['command'] as String? ?? '').trim(),
      description: (json['description'] as String? ?? '').trim(),
      terminalId: (json['terminalId'] as String? ?? '').trim(),
      parentId: (json['parentId'] as String? ?? '').trim(),
      depth: (json['depth'] as num?)?.toInt() ?? 0,
      agent: (json['agent'] as String? ?? '').trim(),
      summary: (json['summary'] as String? ?? '').trim(),
      hasReport: json['hasReport'] == true,
      startedAtMs: (json['startedAtMs'] as num?)?.toInt() ?? 0,
      endedAtMs: (json['endedAtMs'] as num?)?.toInt() ?? 0,
      exitCode: (json['exitCode'] as num?)?.toInt(),
    );
  }
}

/// 后台任务与多级派发树快照（来自 tasks 流帧或 discView.memberTasks）。
class ChatTasksState {
  const ChatTasksState({
    this.terminal = '',
    this.runningCount = 0,
    this.items = const [],
  });

  final String terminal;
  final int runningCount;
  final List<ChatTaskItem> items;

  factory ChatTasksState.fromJson(Map<String, Object?> json) {
    final rawItems = json['items'];
    return ChatTasksState(
      terminal: (json['terminal'] as String? ?? '').trim(),
      runningCount: (json['runningCount'] as num?)?.toInt() ?? 0,
      items: rawItems is List
          ? [
              for (final item in rawItems)
                if (item is Map)
                  ChatTaskItem.fromJson(item.cast<String, Object?>()),
            ]
          : const [],
    );
  }
}

/// 已结束派发 worker / 失败任务在底部完成胶囊中的保留时长（与桌面端 10 分钟口径一致）。
const chatTaskEndedRetainTTL = Duration(minutes: 10);

/// 筛出应在后台任务条展示的任务集合：全部运行中任务 + 10 分钟内已结束的派发 worker 或失败任务。
List<ChatTaskItem> filterVisibleChatTasks(
  List<ChatTaskItem> items, {
  DateTime? now,
}) {
  if (items.isEmpty) return const [];
  final clock = now ?? DateTime.now();
  final out = <ChatTaskItem>[];
  for (final it in items) {
    if (it.status == 'running') {
      out.add(it);
      continue;
    }
    if (it.kind != 'worker' && it.status != 'failed') continue;
    if (it.endedAtMs > 0 &&
        clock.difference(DateTime.fromMillisecondsSinceEpoch(it.endedAtMs)) >
            chatTaskEndedRetainTTL) {
      continue;
    }
    out.add(it);
  }
  return out;
}

/// 计算可见后台任务集合的稳定签名，用于判断是否已被用户点 × 隐藏或有新任务到来。
String chatTasksSignature(int runningCount, List<ChatTaskItem> visible) {
  if (runningCount <= 0 && visible.isEmpty) return '';
  final buf = StringBuffer('$runningCount');
  for (final it in visible) {
    buf
      ..write('|')
      ..write(it.id)
      ..write(':')
      ..write(it.status)
      ..write(':')
      ..write(it.depth)
      ..write(':')
      ..write(it.terminalId)
      ..write(':')
      ..write(it.endedAtMs);
  }
  return buf.toString();
}

/// 实时 Todo 条目（来自 todos 流帧或 discView.memberTodos）。
class ChatTodoItem {
  const ChatTodoItem({
    required this.content,
    required this.status,
    this.activeForm = '',
  });

  final String content;
  final String status; // pending | in_progress | completed
  final String activeForm;

  factory ChatTodoItem.fromJson(Map<String, Object?> json) {
    return ChatTodoItem(
      content: (json['content'] as String? ?? '').trim(),
      status: (json['status'] as String? ?? 'pending').trim(),
      activeForm: (json['activeForm'] as String? ?? '').trim(),
    );
  }
}

List<ChatTodoItem> parseChatTodos(Object? raw) {
  if (raw is! List) return const [];
  final out = <ChatTodoItem>[];
  for (final item in raw) {
    if (item is! Map) continue;
    final todo = ChatTodoItem.fromJson(item.cast<String, Object?>());
    if (todo.content.isNotEmpty) out.add(todo);
  }
  return out;
}

String chatTodosSignature(List<ChatTodoItem> items) {
  if (items.isEmpty) return '';
  return [
    for (final it in items) '${it.status}:${it.content}:${it.activeForm}',
  ].join('\x1f');
}

/// 上下文窗口构成单项。
class ChatContextCategory {
  const ChatContextCategory({
    required this.id,
    required this.name,
    required this.tokens,
    this.percent,
    required this.kind,
  });

  final String id;
  final String name;
  final int tokens;
  final double? percent;
  final String kind; // used | buffer | free | deferred

  factory ChatContextCategory.fromJson(Map<String, Object?> json) {
    return ChatContextCategory(
      id: (json['id'] as String? ?? '').trim(),
      name: (json['name'] as String? ?? '').trim(),
      tokens: (json['tokens'] as num?)?.toInt() ?? 0,
      percent: (json['percent'] as num?)?.toDouble(),
      kind: (json['kind'] as String? ?? 'used').trim(),
    );
  }
}

class ChatContextSectionItem {
  const ChatContextSectionItem({
    required this.name,
    this.detail = '',
    this.tokens = 0,
    this.source = '',
  });

  final String name;
  final String detail;
  final int tokens;
  final String source;

  factory ChatContextSectionItem.fromJson(Map<String, Object?> json) {
    return ChatContextSectionItem(
      name: (json['name'] as String? ?? '').trim(),
      detail: (json['detail'] as String? ?? '').trim(),
      tokens: (json['tokens'] as num?)?.toInt() ?? 0,
      source: (json['source'] as String? ?? '').trim(),
    );
  }
}

class ChatContextSection {
  const ChatContextSection({
    required this.id,
    required this.name,
    required this.count,
    this.tokens = 0,
    this.items = const [],
  });

  final String id;
  final String name;
  final int count;
  final int tokens;
  final List<ChatContextSectionItem> items;

  factory ChatContextSection.fromJson(Map<String, Object?> json) {
    final rawItems = json['items'];
    return ChatContextSection(
      id: (json['id'] as String? ?? '').trim(),
      name: (json['name'] as String? ?? '').trim(),
      count: (json['count'] as num?)?.toInt() ?? 0,
      tokens: (json['tokens'] as num?)?.toInt() ?? 0,
      items: rawItems is List
          ? [
              for (final item in rawItems)
                if (item is Map)
                  ChatContextSectionItem.fromJson(item.cast<String, Object?>()),
            ]
          : const [],
    );
  }
}

/// session.chat.context 响应或 session.context 降级封装。
class ChatContextBreakdown {
  const ChatContextBreakdown({
    this.terminal = '',
    this.agent = '',
    this.sessionId = '',
    this.model = '',
    this.known = false,
    this.detailed = false,
    this.totalTokens = 0,
    this.maxTokens = 0,
    this.percent,
    this.autoCompactEnabled = false,
    this.autoCompactThreshold = 0,
    this.autoCompactRemaining = 0,
    this.categories = const [],
    this.sections = const [],
    this.error = '',
  });

  final String terminal;
  final String agent;
  final String sessionId;
  final String model;
  final bool known;
  final bool detailed;
  final int totalTokens;
  final int maxTokens;
  final int? percent;
  final bool autoCompactEnabled;
  final int autoCompactThreshold;
  final int autoCompactRemaining;
  final List<ChatContextCategory> categories;
  final List<ChatContextSection> sections;
  final String error;

  factory ChatContextBreakdown.fromJson(Map<String, Object?> json) {
    final rawCats = json['categories'];
    final rawSecs = json['sections'];
    // 兼容 session.context（used/window）与 session.chat.context（totalTokens/maxTokens）。
    final total =
        (json['totalTokens'] as num?)?.toInt() ??
        (json['used'] as num?)?.toInt() ??
        0;
    final maxT =
        (json['maxTokens'] as num?)?.toInt() ??
        (json['window'] as num?)?.toInt() ??
        0;
    return ChatContextBreakdown(
      terminal: (json['terminal'] as String? ?? '').trim(),
      agent: (json['agent'] as String? ?? '').trim(),
      sessionId: (json['sessionId'] as String? ?? '').trim(),
      model: (json['model'] as String? ?? '').trim(),
      known: json['known'] == true,
      detailed: json['detailed'] == true,
      totalTokens: total,
      maxTokens: maxT,
      percent: (json['percent'] as num?)?.toInt(),
      autoCompactEnabled: json['autoCompactEnabled'] == true,
      autoCompactThreshold: (json['autoCompactThreshold'] as num?)?.toInt() ?? 0,
      autoCompactRemaining: (json['autoCompactRemaining'] as num?)?.toInt() ?? 0,
      categories: rawCats is List
          ? [
              for (final item in rawCats)
                if (item is Map)
                  ChatContextCategory.fromJson(item.cast<String, Object?>()),
            ]
          : const [],
      sections: rawSecs is List
          ? [
              for (final item in rawSecs)
                if (item is Map)
                  ChatContextSection.fromJson(item.cast<String, Object?>()),
            ]
          : const [],
      error: (json['error'] as String? ?? '').trim(),
    );
  }
}

/// 紧凑 Token 数量格式（与桌面端 formatTokenUpper 一致：84.6K / 1.2M / 950）。
String formatCompactTokens(int tokens) {
  if (tokens < 0) return '0';
  if (tokens >= 1000000) {
    final m = tokens / 1000000;
    return m >= 10 ? '${m.toStringAsFixed(0)}M' : '${m.toStringAsFixed(1)}M';
  }
  if (tokens >= 1000) {
    final k = tokens / 1000;
    return k >= 100 ? '${k.toStringAsFixed(0)}K' : '${k.toStringAsFixed(1)}K';
  }
  return '$tokens';
}

/// task.show 安全查询结果（零宿主机路径）。
class TaskLookupInfo {
  const TaskLookupInfo({
    required this.id,
    this.title = '',
    this.status = '',
    this.agent = '',
    this.summary = '',
    this.terminalId = '',
    this.worktreeId = '',
    this.workerRunning = false,
    this.nativeSessionId = '',
    this.hasReport = false,
    this.discussionKey = '',
    this.startedAtMs = 0,
    this.endedAtMs = 0,
  });

  final String id;
  final String title;
  final String status;
  final String agent;
  final String summary;
  final String terminalId;
  final String worktreeId;
  final bool workerRunning;
  final String nativeSessionId;
  final bool hasReport;
  final String discussionKey;
  final int startedAtMs;
  final int endedAtMs;

  factory TaskLookupInfo.fromJson(Map<String, Object?> json) {
    return TaskLookupInfo(
      id: (json['id'] as String? ?? '').trim(),
      title: (json['title'] as String? ?? '').trim(),
      status: (json['status'] as String? ?? '').trim(),
      agent: (json['agent'] as String? ?? '').trim(),
      summary: (json['summary'] as String? ?? '').trim(),
      terminalId: (json['terminalId'] as String? ?? '').trim(),
      worktreeId: (json['worktreeId'] as String? ?? '').trim(),
      workerRunning: json['workerRunning'] == true,
      nativeSessionId: (json['nativeSessionId'] as String? ?? '').trim(),
      hasReport: json['hasReport'] == true,
      discussionKey: (json['discussionKey'] as String? ?? '').trim(),
      startedAtMs: (json['startedAtMs'] as num?)?.toInt() ?? 0,
      endedAtMs: (json['endedAtMs'] as num?)?.toInt() ?? 0,
    );
  }
}

/// task.report.read 安全 UTF-8 报告响应。
class TaskReportDoc {
  const TaskReportDoc({
    required this.taskId,
    required this.name,
    required this.content,
    required this.size,
  });

  final String taskId;
  final String name;
  final String content;
  final int size;

  factory TaskReportDoc.fromJson(Map<String, Object?> json) {
    return TaskReportDoc(
      taskId: (json['taskId'] as String? ?? '').trim(),
      name: (json['name'] as String? ?? '').trim(),
      content: json['content'] as String? ?? '',
      size: (json['size'] as num?)?.toInt() ?? 0,
    );
  }
}
