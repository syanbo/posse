import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../app_state.dart';
import '../history/history.dart';
import '../history/models.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../workspace/models.dart';
import '../workspace/workspace.dart';
import 'markdown_view.dart';
import 'models.dart';

/// 匹配到的单个独立词边界任务号。
class TaskIdMatch {
  const TaskIdMatch({
    required this.start,
    required this.end,
    required this.id,
  });

  final int start;
  final int end;
  final String id;
}

bool _isHexLower(int code) =>
    (code >= 0x30 && code <= 0x39) || (code >= 0x61 && code <= 0x66);

bool _isAlnum(int code) =>
    (code >= 0x30 && code <= 0x39) ||
    (code >= 0x41 && code <= 0x5A) ||
    (code >= 0x61 && code <= 0x7A);

bool _isWordByte(int code) => _isAlnum(code) || code == 0x5F; // '_'

bool _isTokenDelim(int code) => switch (code) {
  0x20 || // ' '
  0x09 || // '\t'
  0x0A || // '\n'
  0x0D || // '\r'
  0x27 || // '\''
  0x22 || // '"'
  0x3C || // '<'
  0x3E || // '>'
  0x28 || // '('
  0x29 || // ')'
  0x5B || // '['
  0x5D || // ']'
  0x7B || // '{'
  0x7D || // '}'
  0x60 || // '`'
  0x2C || // ','
  0x3B || // ';'
  0x7C || // '|'
  0x21 => true, // '!'
  _ => false,
};

/// 严格校验字符串是否为 10 字符独立任务号 `k_[0-9a-f]{8}`。
bool isExactTaskId(String s) {
  if (s.length != 10 || s.codeUnitAt(0) != 0x6B || s.codeUnitAt(1) != 0x5F) {
    return false;
  }
  for (var i = 2; i < 10; i++) {
    if (!_isHexLower(s.codeUnitAt(i))) return false;
  }
  return true;
}

/// 从 `worker:k_22222222` 或纯 `k_22222222` 提取规范任务号。
String? extractTaskId(String raw) {
  final s = raw.trim();
  if (isExactTaskId(s)) return s;
  if (s.startsWith('worker:')) {
    final rest = s.substring('worker:'.length).trim();
    if (isExactTaskId(rest)) return rest;
  }
  return null;
}

/// 判断 `s[start..end]` 所属的非分隔 token 是否位于 URL、文件路径或带扩展名文件名中，
/// 与桌面端 `internal/app/markdown.go` `isInsidePathOrURLToken` 规则保持完全一致。
bool _isInsidePathOrUrlToken(
  String s,
  int start,
  int end,
  String prevText,
  String nextText,
) {
  // 1. 紧跟 .<alnum>（如 k_1234abcd.md），保留句末 k_1234abcd. / k_1234abcd. Next。
  final after = end < s.length ? s.substring(end) : nextText;
  if (after.length >= 2 &&
      after.codeUnitAt(0) == 0x2E &&
      _isAlnum(after.codeUnitAt(1))) {
    return true;
  }
  // 前紧贴 '.'（如 foo.k_1234abcd 或隐藏文件 .k_1234abcd）。
  final beforeCode = start > 0
      ? s.codeUnitAt(start - 1)
      : (prevText.isNotEmpty ? prevText.codeUnitAt(prevText.length - 1) : 0);
  if (beforeCode == 0x2E) return true;

  // 2. 向左扫描所属非分隔 token 前缀（跨相邻内联节点拼接）。
  var tokStart = start;
  while (tokStart > 0 && !_isTokenDelim(s.codeUnitAt(tokStart - 1))) {
    tokStart--;
  }
  var leftTok = s.substring(tokStart, start);
  if (tokStart == 0 && prevText.isNotEmpty) {
    var pStart = prevText.length;
    while (pStart > 0 && !_isTokenDelim(prevText.codeUnitAt(pStart - 1))) {
      pStart--;
    }
    leftTok = prevText.substring(pStart) + leftTok;
  }

  // 3. 向右扫描所属非分隔 token 后缀。
  var tokEnd = end;
  while (tokEnd < s.length && !_isTokenDelim(s.codeUnitAt(tokEnd))) {
    tokEnd++;
  }
  var rightTok = s.substring(end, tokEnd);
  if (tokEnd == s.length && nextText.isNotEmpty) {
    var nEnd = 0;
    while (nEnd < nextText.length && !_isTokenDelim(nextText.codeUnitAt(nEnd))) {
      nEnd++;
    }
    rightTok = rightTok + nextText.substring(0, nEnd);
  }

  // 所在 token 含路径分隔符（'/' 或 '\'）或 URL 前缀一律排除。
  if (leftTok.contains('/') ||
      leftTok.contains(r'\') ||
      rightTok.contains('/') ||
      rightTok.contains(r'\')) {
    return true;
  }
  if (leftTok.contains('://')) return true;
  final low = leftTok.toLowerCase();
  return low.startsWith('www.') || low.startsWith('mailto:');
}

/// 在正文中查找全部严格词边界的 `k_[0-9a-f]{8}` 任务号，排除路径、扩展名、URL、长 hex 与带前缀标识符。
List<TaskIdMatch> findTaskIdMatches(
  String s, {
  String prevText = '',
  String nextText = '',
}) {
  if (s.length < 10 || !s.contains('k_')) return const [];
  final out = <TaskIdMatch>[];
  var i = 0;
  while (i <= s.length - 10) {
    final start = s.indexOf('k_', i);
    if (start < 0 || start + 10 > s.length) break;
    final end = start + 10;
    final candidate = s.substring(start, end);
    if (!isExactTaskId(candidate)) {
      i = start + 2;
      continue;
    }
    final prevCode = start > 0
        ? s.codeUnitAt(start - 1)
        : (prevText.isNotEmpty ? prevText.codeUnitAt(prevText.length - 1) : 0);
    final nextCode = end < s.length
        ? s.codeUnitAt(end)
        : (nextText.isNotEmpty ? nextText.codeUnitAt(0) : 0);
    if ((prevCode != 0 && _isWordByte(prevCode)) ||
        (nextCode != 0 && _isWordByte(nextCode))) {
      i = start + 2;
      continue;
    }
    if (_isInsidePathOrUrlToken(s, start, end, prevText, nextText)) {
      i = end;
      continue;
    }
    out.add(TaskIdMatch(start: start, end: end, id: candidate));
    i = end;
  }
  return out;
}

void _showTaskNotice(
  BuildContext context,
  String message,
  void Function(String)? onNotice,
) {
  if (onNotice != null) {
    onNotice(message);
    return;
  }
  if (!context.mounted) return;
  ScaffoldMessenger.maybeOf(context)
    ?..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(message)));
}

SessionTab? _findLiveTabInModel(PosseAppModel model, String terminalId) {
  if (terminalId.isEmpty) return null;
  for (final list in model.tabs.values) {
    for (final t in list) {
      if (t.terminalId == terminalId) return t;
    }
  }
  return null;
}

/// 正在查询中的任务号单飞锁，防止慢网双击同一任务芯片推入重复页面。
final _inFlightTaskJumps = <String>{};

/// 按任务号查询 `task.show` 并执行统一跳转：
/// 1. 存活 worker 直跳终端；
/// 2. 含只读报告（hasReport）打开只读 Markdown 报告页（task.report.read）；
/// 3. 含 nativeSessionId + agent 跳转历史会话详情；
/// 4. 均缺失时轻提示。
Future<void> openTaskById(
  BuildContext context,
  PosseAppModel model,
  String taskId, {
  String? fallbackWorktreeId,
  void Function(String)? onNotice,
  bool Function()? isCurrent,
}) async {
  final id = taskId.trim();
  if (!isExactTaskId(id)) return;
  if (!_inFlightTaskJumps.add(id)) return;
  final rpc = model.rpc;
  final activeId = model.activeId;
  final l = context.l10n;
  if (rpc == null) {
    _inFlightTaskJumps.remove(id);
    _showTaskNotice(context, l.errorNotConnected, onNotice);
    return;
  }
  bool stillValid() =>
      identical(rpc, model.rpc) &&
      model.activeId == activeId &&
      (isCurrent?.call() ?? true);
  try {
    final res = await rpc.call('task.show', {'taskId': id});
    if (!context.mounted || !stillValid()) return;
    final info = TaskLookupInfo.fromJson(res);
    if (info.workerRunning && info.terminalId.isNotEmpty) {
      final live = _findLiveTabInModel(model, info.terminalId);
      final tab =
          live ??
          SessionTab(
            worktreeId: info.worktreeId.isNotEmpty
                ? info.worktreeId
                : (fallbackWorktreeId ?? ''),
            terminalId: info.terminalId,
            title: info.title.isNotEmpty ? info.title : info.id,
            agent: info.agent.isNotEmpty ? info.agent : null,
            sessionId: info.nativeSessionId.isNotEmpty
                ? info.nativeSessionId
                : null,
            taskId: info.id,
            taskTitle: info.title.isNotEmpty ? info.title : null,
            unlisted: true,
          );
      openSession(context, model, tab);
      return;
    }
    if (info.hasReport) {
      await Navigator.of(context).push<void>(
        MaterialPageRoute<void>(
          builder: (_) => TaskReportScreen(
            model: model,
            taskId: info.id.isNotEmpty ? info.id : id,
            title: info.title,
          ),
        ),
      );
      return;
    }
    if (info.nativeSessionId.isNotEmpty && info.agent.isNotEmpty) {
      final updatedAt = info.endedAtMs > 0
          ? DateTime.fromMillisecondsSinceEpoch(info.endedAtMs)
          : (info.startedAtMs > 0
                ? DateTime.fromMillisecondsSinceEpoch(info.startedAtMs)
                : null);
      await Navigator.of(context).push<void>(
        MaterialPageRoute<void>(
          builder: (_) => HistorySessionScreen(
            model: model,
            session: HistorySession(
              agent: info.agent,
              id: info.nativeSessionId,
              title: info.title.isNotEmpty ? info.title : info.id,
              cwd: '',
              branch: '',
              updatedAt: updatedAt,
              messages: 0,
              path: '',
            ),
          ),
        ),
      );
      return;
    }
    _showTaskNotice(context, l.chatTaskJumpUnavailable(id), onNotice);
  } on RpcException catch (e) {
    if (!context.mounted || !stillValid()) return;
    if (e.code == 'not_found') {
      _showTaskNotice(context, l.chatTaskNotFound(id), onNotice);
      return;
    }
    _showTaskNotice(context, friendlyError(e, l), onNotice);
  } catch (e) {
    if (!context.mounted || !stillValid()) return;
    _showTaskNotice(context, friendlyError(e, l), onNotice);
  } finally {
    _inFlightTaskJumps.remove(id);
  }
}

/// 点击后台任务条中的单条任务：存活 worker 直达终端，已结束任务走 task.show 跳转报告或历史会话。
Future<void> openChatTaskItem(
  BuildContext context,
  PosseAppModel model,
  ChatTaskItem item, {
  String? fallbackWorktreeId,
  void Function(String)? onNotice,
  bool Function()? isCurrent,
}) async {
  final taskId =
      extractTaskId(item.id) ?? extractTaskId(item.description);
  if (item.isRunning && item.terminalId.isNotEmpty) {
    final live = _findLiveTabInModel(model, item.terminalId);
    final tab =
        live ??
        SessionTab(
          worktreeId: fallbackWorktreeId ?? '',
          terminalId: item.terminalId,
          title: item.command.isNotEmpty
              ? item.command
              : (item.description.isNotEmpty ? item.description : item.id),
          agent: item.agent.isNotEmpty ? item.agent : null,
          taskId: taskId,
          unlisted: true,
        );
    openSession(context, model, tab);
    return;
  }
  if (taskId != null) {
    await openTaskById(
      context,
      model,
      taskId,
      fallbackWorktreeId: fallbackWorktreeId,
      onNotice: onNotice,
      isCurrent: isCurrent,
    );
    return;
  }
  if (item.terminalId.isNotEmpty) {
    final live = _findLiveTabInModel(model, item.terminalId);
    if (live != null) {
      openSession(context, model, live);
      return;
    }
    openSession(
      context,
      model,
      SessionTab(
        worktreeId: fallbackWorktreeId ?? '',
        terminalId: item.terminalId,
        title: item.command.isNotEmpty ? item.command : item.id,
        agent: item.agent.isNotEmpty ? item.agent : null,
        unlisted: true,
      ),
    );
  }
}

/// 只读 Markdown 任务报告页：经 `task.report.read` 读取任务报告正文，零写入控件。
class TaskReportScreen extends StatefulWidget {
  const TaskReportScreen({
    super.key,
    required this.model,
    required this.taskId,
    this.title = '',
  });

  final PosseAppModel model;
  final String taskId;
  final String title;

  @override
  State<TaskReportScreen> createState() => _TaskReportScreenState();
}

class _TaskReportScreenState extends State<TaskReportScreen> {
  TaskReportDoc? _doc;
  Object? _error;
  var _loading = true;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() async {
    final rpc = widget.model.rpc;
    if (rpc == null) {
      if (mounted) {
        setState(() {
          _loading = false;
          _error = const PhoneError(PhoneError.notConnected);
        });
      }
      return;
    }
    setState(() {
      _loading = true;
      _error = null;
    });
    try {
      final res = await rpc.call('task.report.read', {'taskId': widget.taskId});
      if (!mounted) return;
      setState(() {
        _doc = TaskReportDoc.fromJson(res);
        _loading = false;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _error = e;
        _loading = false;
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final doc = _doc;
    final headerTitle = widget.title.isNotEmpty
        ? widget.title
        : (doc != null && doc.name.isNotEmpty
              ? doc.name
              : l.chatTaskReportTitle);
    return Scaffold(
      appBar: AppBar(
        titleSpacing: 0,
        title: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            Text(headerTitle, overflow: TextOverflow.ellipsis),
            const SizedBox(height: 2),
            Text(
              doc != null && doc.name.isNotEmpty
                  ? '${widget.taskId} · ${doc.name}'
                  : widget.taskId,
              overflow: TextOverflow.ellipsis,
              style: mono(Fs.small, color: c.muted),
            ),
          ],
        ),
        actions: [
          if (doc != null && doc.content.isNotEmpty)
            IconButton(
              tooltip: l.commonCopy,
              icon: const ReiconView(Reicons.copy),
              onPressed: () async {
                await Clipboard.setData(ClipboardData(text: doc.content));
                if (!context.mounted) return;
                ScaffoldMessenger.maybeOf(context)
                  ?..hideCurrentSnackBar()
                  ..showSnackBar(SnackBar(content: Text(l.commonCopied)));
              },
            ),
        ],
        bottom: PreferredSize(
          preferredSize: const Size.fromHeight(1),
          child: Divider(height: 1, color: c.line),
        ),
      ),
      body: SideSafe(
        child: _loading
            ? const Center(child: PosseLoader())
            : _error != null
            ? Center(
                child: Padding(
                  padding: const EdgeInsets.all(24),
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      NoticeBar(friendlyError(_error!, l)),
                      const SizedBox(height: 12),
                      FilledButton(
                        onPressed: _load,
                        child: Text(l.commonRetry),
                      ),
                    ],
                  ),
                ),
              )
            : SelectionArea(
                child: SingleChildScrollView(
                  padding: const EdgeInsets.fromLTRB(16, 16, 16, 32),
                  child: MarkdownView(
                    doc?.content ?? '',
                    copyActions: true,
                    onTapTaskId: (id) =>
                        unawaited(openTaskById(context, widget.model, id)),
                    style: TextStyle(
                      fontSize: Fs.body,
                      height: Lh.read,
                      color: c.text,
                    ),
                  ),
                ),
              ),
      ),
    );
  }
}
