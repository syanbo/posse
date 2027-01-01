import 'dart:async';
import 'dart:convert';
import 'dart:math' as math;

import 'package:file_selector/file_selector.dart' show openFiles;
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:image_picker/image_picker.dart';
import 'package:scrollview_observer/scrollview_observer.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../workspace/models.dart';
import 'clipboard_paste.dart';
import 'image_pick.dart';
import 'image_upload.dart';
import 'merge.dart';
import 'permission.dart';
import 'prompt.dart';
import 'send.dart';
import 'transcript.dart';
import 'anchor.dart';
import '../files/files.dart';
import '../workspace/session_actions.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'bubbles.dart';
import 'cards.dart';
import 'chat_image.dart';
import 'composer.dart';
import 'composer_attachments.dart';
import 'context_meter.dart';
import 'dock_widgets.dart';
import 'draft.dart';
import 'echo.dart';
import 'models.dart';
import 'session_bar.dart';
import 'media.dart';
import 'task_jump.dart';
import 'tools.dart';
import '../snippets/snippets_model.dart';
import '../snippets/snippets_sheet.dart';
import '../voice/voice_bar.dart';
import '../voice/voice_config.dart';
import '../voice/voice_controller.dart';
import '../ui/reicon.dart';

export 'bubbles.dart';
export 'cards.dart';
export 'chat_style.dart';
export 'session_bar.dart';

class ChatScreen extends StatefulWidget {
  const ChatScreen({
    super.key,
    required this.model,
    required this.tab,
    this.onOpenTerminal,
  });

  final PosseAppModel model;
  final SessionTab tab;

  /// 打开终端视图。放在外面，避免对话页依赖原生终端插件。
  final ValueChanged<SessionTab>? onOpenTerminal;

  @override
  State<ChatScreen> createState() => _ChatScreenState();
}

typedef _InputDraft = ({String caption, List<ComposerAttachment> attachments});

class _ChatScreenState extends State<ChatScreen> {
  var _window = ChatWindow();
  final _input = TextEditingController();
  final _focus = FocusNode();
  late final VoiceController _voice;
  (String?, String?)? _voiceOrigin;
  final _scroll = ScrollController();
  late final ListObserverController _observer = ListObserverController(
    controller: _scroll,
  )..cacheJumpIndexOffset = false;
  late final ChatScrollObserver _chatObserver = ChatScrollObserver(_observer)
    ..fixedPositionOffset = 80
    ..toRebuildScrollViewCallback = () {
      if (mounted) setState(() {});
    };
  SessionTab? _tab;
  RpcStream? _chat;
  RpcStream? _tabs;
  String? _chatSubId;
  PhoneRpc? _bound;
  (String?, String?)? _subscribedSession;
  var _sessionEpoch = 0;
  final _inputDrafts = <(String?, String?), _InputDraft>{};
  final _submissions = <(String?, String?), _InputDraft>{};

  /// 最近一次因响应丢失返回 unknown 的提交请求 ID，原样重发时复用同一 requestId 触发电脑端 60s 幂等去重。
  final _retryRequestIds =
      <(String?, String?), ({String signature, String requestId})>{};
  var _reqSeq = 0;
  var _programmaticInputUpdate = false;
  var _lastInputText = '';
  var _perm = const LivePermission();
  var _sending = false;
  var _loadingEarlier = false;
  var _earlierFailed = false;
  DateTime? _earlierRetryAt;
  var _autoBackfillPages = 0;

  /// 正在上传的图片：第几张、共几张、这一张传了多少。没在传时为空。
  (int, int, double)? _upload;

  /// 附加视频、文件的上传进度（第几个、共几个、这个传了多少）。和发送时传图片的 [_upload] 分开记：
  /// 附加还没传完时可以先发一条，两边不互相盖掉进度、也不替对方收起进度条
  (int, int, double)? _attach;

  /// 正在跑的附加次数：上一次还在传时又选了一次，先传完的那次不收起进度条
  var _attachRuns = 0;

  /// 托盘里的待发附件（未上传的相册图片或已上传的文件/视频）。
  final _attachments = <ComposerAttachment>[];
  /// 伴随本地附件保存原始 XFile，供忙碌态改走 session.chat.upload.* 分块暂存上传而不传宿主机路径。
  final _localFiles = <ComposerAttachment, XFile>{};
  var _attachmentSeq = 0;
  late final String _draftHostKey;
  late final ChatImageCache _imageCache = ChatImageCache(() => _rpc);

  /// 活跃会话队列、后台多级任务树、Todo 与上下文明细状态（与桌面停靠栈同构）。
  var _queue = const ChatQueueState();
  var _queueCollapsed = false;
  final _queueBusyIds = <String>{};
  var _queueResuming = false;
  var _chatQueueUnsupported = false;
  var _stopping = false;
  var _tasks = const ChatTasksState();
  var _tasksCollapsed = false;
  var _tasksUserToggled = false;
  var _tasksHadRunning = false;
  var _tasksDismissedSig = '';
  List<ChatTodoItem> _todos = const [];
  var _todosCollapsed = false;
  var _todosDismissedSig = '';
  Timer? _todosAutoHideTimer;
  ChatContextBreakdown? _contextBreakdown;
  var _chatExtrasUnsupported = false;
  Timer? _contextTimer;

  int _nextAttachmentRef({bool hasPending = false}) {
    if (_attachments.isEmpty && !hasPending) _attachmentSeq = 0;
    return ++_attachmentSeq;
  }

  /// 已经传到电脑上的图片和路径。发送失败后重发不再传一遍。
  final _uploaded = <Uint8List, String>{};

  /// 发出去、会话文件里还没出现的话。
  var _echoes = LocalEchoes();

  /// 人在看更早的消息时，底部又来了新内容。不用观察器的位置回调：它推迟到帧后，
  /// 每次布局都发，先后次序和贴底的跳转对不上，按钮会闪或在底部亮着。
  var _newBelow = false;

  /// 自己刚发了话：之后的新内容都贴底跟着，直到人自己拖动列表。
  var _stick = false;

  /// 电脑推来的 agent 状态行（终端底部转圈那一行），没有时为空。
  String? _status;
  final _statusText = ValueNotifier<String?>(null);

  /// 电脑推来的、agent 正在写的那段回复（posse.draft.v1），没有时为空。
  String? _draft;
  final _draftText = ValueNotifier<String?>(null);

  /// 缓存已折叠的消息列表与稳定行键，避免同帧 `_tail()` / `_anchor()` / `build()` 重复折叠。
  int _windowVersion = 0;
  int _cachedTranscriptVersion = -1;
  bool? _cachedShowReasoning;
  List<TranscriptEntry> _cachedEntries = const [];
  List<String> _cachedEntryKeys = const [];

  (List<TranscriptEntry>, List<String>) _foldedTranscript(bool showReasoning) {
    if (_cachedTranscriptVersion == _windowVersion &&
        _cachedShowReasoning == showReasoning) {
      return (_cachedEntries, _cachedEntryKeys);
    }
    final entries = foldTranscript(
      showReasoning ? _window.messages : withoutReasoning(_window.messages),
    ).toList();
    final keys = transcriptKeys(entries);
    _cachedTranscriptVersion = _windowVersion;
    _cachedShowReasoning = showReasoning;
    _cachedEntries = entries;
    _cachedEntryKeys = keys;
    return (entries, keys);
  }

  /// 电脑那边草稿的全文：后续帧多半只带新加的一段（append），要接在它后面。
  /// 正式回复到了只藏起 [_draft]，这份留着，电脑接着往同一块后面加时才接得上。
  String _draftBase = '';

  /// 这个会话的终端已经不在了：输入框停用，顶上说一声。
  var _ended = false;
  var _gone = false;
  var _openGen = 0;
  Future<void> _gate = Future<void>.value();
  String? _notice;

  Timer? _noticeTimer;

  /// 一次性的提示，[noticeLife] 后自己消失；期间换了别的提示就不动它。
  void _flash(String? text) {
    if (!mounted) return;
    _noticeTimer?.cancel();
    setState(() => _notice = text);
    if (text == null) return;
    _noticeTimer = Timer(noticeLife, () {
      if (mounted && _notice == text) setState(() => _notice = null);
    });
  }

  SessionTab get tab => _tab ?? widget.tab;

  (String?, String?) get _session => (tab.agent, tab.sessionId);

  PhoneRpc? get _rpc => widget.model.rpc;

  @override
  void initState() {
    super.initState();
    _voice = VoiceController(
      readConfig: () {
        _voiceOrigin = _session;
        return VoiceConfig.fromSettings(widget.model.settings);
      },
      readContextTerms: _voiceContextTerms,
      onResult: _onVoiceResult,
      onPermissionDenied: (issue) {
        if (mounted) {
          unawaited(
            showVoicePermissionDialog(context, needSpeech: issue.needSpeech),
          );
        }
      },
      onNotice: (code) {
        if (!mounted) return;
        if (isVoiceConfigError(code)) {
          unawaited(
            showVoiceConfigPrompt(context, model: widget.model, code: code),
          );
          return;
        }
        _flash(voiceErrorMessage(context.l10n, code));
      },
    );
    widget.model.addListener(_onModel);
    _scroll.addListener(_onScroll);
    _draftHostKey = widget.model.draftHostKey;
    _restoreDraft();
    _input.addListener(_onInputChanged);
    _scheduleOpen();
    _contextTimer = Timer.periodic(const Duration(seconds: 15), (_) {
      if (!appAway && mounted) unawaited(_refreshContext());
    });
  }

  ComposerAttachment _rehydrateAttachment(ComposerAttachment a) {
    var out = a;
    if (a.isImage && a.isRecalledQueue && a.loadThumb == null) {
      final handle =
          (a.queueImageRef != null && a.queueImageRef!.isNotEmpty)
          ? a.queueImageRef!
          : (a.queueHandle ?? '');
      if (handle.isNotEmpty) {
        final terminalId = tab.terminalId;
        final agent = tab.agent;
        final sessionId = tab.sessionId;
        out = ComposerAttachment(
          name: a.name,
          bytes: a.bytes,
          remotePath: a.remotePath,
          localPath: a.localPath,
          sizeBytes: a.sizeBytes,
          isImage: a.isImage,
          refNumber: a.refNumber,
          queueHandle: a.queueHandle,
          queueImageRef: a.queueImageRef,
          thumbKey: 'qimg:$handle',
          loadThumb: () async {
            final img = await _imageCache.load(
              handle: handle,
              terminal: terminalId,
              agent: agent,
              sessionId: sessionId,
              maxPx: 256,
            );
            return img?.bytes;
          },
        );
      }
    }
    if (out.localPath != null &&
        out.localPath!.isNotEmpty &&
        !_localFiles.containsKey(out)) {
      _localFiles[out] = XFile(out.localPath!, name: out.name);
    }
    return out;
  }

  void _restoreDraft() {
    final saved = widget.model.sessionDrafts.read(
      _draftHostKey,
      tab.terminalId,
    );
    if (saved == null || saved.isEmpty) return;
    if (saved.text.isNotEmpty) {
      _setInputProgrammatically(() {
        _input.value = TextEditingValue(
          text: saved.text,
          selection: TextSelection.collapsed(offset: saved.text.length),
        );
      });
    }
    if (saved.attachments.isNotEmpty) {
      _attachments.addAll(saved.attachments.map(_rehydrateAttachment));
    }
    _attachmentSeq = saved.attachmentSeq;
    for (final a in _attachments) {
      final ref = a.refNumber ?? 0;
      if (ref > _attachmentSeq) _attachmentSeq = ref;
    }
  }

  void _persistDraft({bool flush = false}) {
    final sending = _submissions[_session]?.attachments;
    final unsent = [
      for (final item in _attachments)
        if (!(sending?.contains(item) ?? false)) item,
    ];
    widget.model.sessionDrafts.save(
      hostKey: _draftHostKey,
      terminalId: tab.terminalId,
      text: _input.text,
      attachments: unsent,
      attachmentSeq: _attachmentSeq,
    );
    if (flush) {
      unawaited(widget.model.sessionDrafts.flush());
    }
  }

  void _setInputProgrammatically(void Function() fn) {
    _programmaticInputUpdate = true;
    try {
      fn();
      _lastInputText = _input.text;
    } finally {
      _programmaticInputUpdate = false;
    }
  }

  void _onInputChanged() {
    final text = _input.text;
    if (text == _lastInputText) return;
    _lastInputText = text;
    if (!_programmaticInputUpdate) {
      // 用户主动编辑或清空输入框后立即失效旧的 unknown 重试 requestId，防止后续重输同文案被误去重。
      _retryRequestIds.remove(_session);
    }
    _persistDraft();
  }

  String? _lastUserMessageKey() {
    for (var i = _window.messages.length - 1; i >= 0; i--) {
      final m = _window.messages[i];
      if (m.role == 'user') {
        return '${m.id}\x00${m.timestamp}\x00${m.transcriptOffset}\x00${m.text}';
      }
    }
    return null;
  }

  List<String> _voiceContextTerms() {
    final terms = <String>[];
    if (tab.agent case final a? when a.isNotEmpty) terms.add(a);
    for (final wt in widget.model.worktrees) {
      if (wt.id == tab.worktreeId) {
        if (wt.repo.isNotEmpty) terms.add(wt.repo);
        if (wt.branch.isNotEmpty) terms.add(wt.branch);
        if (wt.name.isNotEmpty) terms.add(wt.name);
        break;
      }
    }
    return terms;
  }

  void _onVoiceResult(String text) {
    if (!mounted) return;
    // 按来源会话归属路由：A→B 时写入 A 的后台草稿；A→B→A 回到原会话时直接写回当前输入框。
    final origin = _voiceOrigin;
    if (origin != null && origin != _session) {
      final prev = _inputDrafts[origin];
      final merged = mergeVoiceDraft(
        current: prev?.caption ?? '',
        start: prev?.caption.length ?? 0,
        end: prev?.caption.length ?? 0,
        incoming: text,
      );
      _inputDrafts[origin] = (
        caption: merged.text,
        attachments: prev?.attachments ?? const [],
      );
      _retryRequestIds.remove(origin);
      return;
    }
    final sel = _input.selection;
    final merged = mergeVoiceDraft(
      current: _input.text,
      start: sel.isValid ? sel.start : _input.text.length,
      end: sel.isValid ? sel.end : _input.text.length,
      incoming: text,
    );
    _input.value = TextEditingValue(
      text: merged.text,
      selection: TextSelection.collapsed(offset: merged.cursor),
    );
    setState(() {});
  }

  /// 倒序列表的偏移 0 是底部。靠近顶部就读更早的消息；回到底部就收起「新消息」。
  void _onScroll() {
    if (!_scroll.hasClients) return;
    _autoBackfillPages = 0;
    final position = _scroll.position;
    if (_newBelow && position.pixels <= 80) {
      setState(() => _newBelow = false);
    }
    if (nearEarliest(position)) unawaited(_loadEarlier());
  }

  void _onModel() {
    if (!mounted) return;
    // 断线时草稿与状态行不再更新，撤掉并同步连接态；连上后电脑会重新推
    if (widget.model.rpc == null) {
      final hadRows = _draft != null || _status != null;
      final before = hadRows ? _tail() : null;
      _draft = null;
      _draftText.value = null;
      _status = null;
      _statusText.value = null;
      if (before != null) _anchor(before);
      if (hadRows || _bound != null) setState(() {});
    }
    if (widget.model.rpc != _bound || _subscribedSession != _session) {
      _scheduleOpen();
    }
  }

  void _scheduleOpen() {
    _gate = _gate.then((_) => _open()).catchError((Object _) {});
  }

  @override
  void dispose() {
    _noticeTimer?.cancel();
    _todosAutoHideTimer?.cancel();
    _contextTimer?.cancel();
    _gone = true;
    _openGen++;
    widget.model.removeListener(_onModel);
    _drop(_bound, chatSubId: _chatSubId, tabsId: _tabs?.id);
    unawaited(_chat?.cancel());
    unawaited(_tabs?.cancel());
    _input.removeListener(_onInputChanged);
    _persistDraft(flush: true);
    _input.dispose();
    _focus.dispose();
    _statusText.dispose();
    _draftText.dispose();
    _voice.dispose();
    _scroll.dispose();
    super.dispose();
  }

  void _drop(PhoneRpc? rpc, {String? chatSubId, String? tabsId}) {
    if (rpc == null) return;
    if (chatSubId != null) {
      unawaited(
        rpc
            .call('nativeChat.unsubscribe', {'subscriptionId': chatSubId})
            .catchError((Object _) => <String, Object?>{}),
      );
    }
    if (tabsId != null) {
      unawaited(
        rpc
            .call('session.tabs.unsubscribe', {'subscriptionId': tabsId})
            .catchError((Object _) => <String, Object?>{}),
      );
    }
  }

  Future<void> _open() async {
    final rpc = _rpc;
    if (_gone || rpc == null) return;
    final reconnect = !identical(rpc, _bound);
    if (!reconnect && _subscribedSession == _session) return;
    final gen = ++_openGen;
    final sameSessionReconnect =
        reconnect && _subscribedSession == _session && _chat != null;
    final previous = _bound;
    final previousChat = _chatSubId;
    final previousChatStream = _chat;
    final previousTabs = reconnect ? _tabs : null;
    var oldDropped = false;
    void dropPrevious() {
      if (oldDropped) return;
      oldDropped = true;
      unawaited(previousChatStream?.cancel());
      unawaited(previousTabs?.cancel());
      _drop(previous, chatSubId: previousChat, tabsId: previousTabs?.id);
    }

    if (!sameSessionReconnect) {
      if (reconnect) {
        _bound = null;
        _tabs = null;
        _chatQueueUnsupported = false;
        _chatExtrasUnsupported = false;
      }
      _chat = null;
      _chatSubId = null;
      dropPrevious();
      if (_gone || !identical(rpc, _rpc)) return;
      final hadResetRows = _status != null || _draft != null;
      final resetBefore = hadResetRows ? _tail() : null;
      _status = null;
      _statusText.value = null;
      _draft = null;
      _draftText.value = null;
      _draftBase = '';
      _queue = const ChatQueueState();
      _tasks = const ChatTasksState();
      _tasksHadRunning = false;
      _tasksUserToggled = false;
      _todos = const [];
      _todosAutoHideTimer?.cancel();
      if (resetBefore != null && mounted) {
        _anchor(resetBefore);
        setState(() {});
      }
    }
    try {
      if (reconnect) {
        final tabs = await rpc.subscribe('session.tabs.subscribe', {
          'worktree': widget.tab.worktreeId,
        });
        if (_gone || !identical(rpc, _rpc)) {
          _drop(rpc, tabsId: tabs.id);
          unawaited(tabs.cancel());
          return;
        }
        _bound = rpc;
        _tabs = tabs;
        tabs.frames.listen((frame) {
          if (mounted && identical(tabs, _tabs) && identical(rpc, _rpc)) {
            _receiveTabs(frame);
          }
        }, onError: (Object _) {});
      }
      if (gen != _openGen || _gone) return;
      _subscribedSession = _session;
      if (!tab.eligible) {
        dropPrevious();
        return;
      }
      final subId =
          '${tab.agent}:${tab.sessionId}:${identityHashCode(this)}:$gen';
      final chat = await rpc.subscribe('nativeChat.subscribe', {
        if (tab.terminalId.isNotEmpty) 'terminal': tab.terminalId,
        'agent': tab.agent,
        'sessionId': tab.sessionId,
        if (tab.transcriptPath != null) 'transcriptPath': tab.transcriptPath,
        'limit': 40,
        'units': 80,
        'maxRaw': 800,
        'alignTurn': true,
        'subscriptionId': subId,
        'capabilities': {'transcriptPending': 1},
      });
      if (gen != _openGen || _gone || !identical(rpc, _rpc)) {
        _drop(rpc, chatSubId: subId);
        unawaited(chat.cancel());
        return;
      }
      _chatSubId = subId;
      _chat = chat;
      unawaited(_refreshContext());
      // 订阅是单订阅流，等动画的这段时间来的帧会留着
      if (!mounted) return;
      await routeSettled(context);
      if (gen != _openGen || _gone) return;
      // 先连后断：同会话重连保留旧 _status/_draft，直到新流首帧到达再退订旧流，避免闪跳。
      chat.frames.listen((frame) {
        if (!mounted || gen != _openGen || !identical(rpc, _rpc)) return;
        dropPrevious();
        if (frame['type'] == 'permission') {
          final id = frame['requestId'];
          if (id is! String || id.isEmpty) return;
          final before = _tail();
          final rawSegs = frame['blockedSegments'];
          final segs = rawSegs is List
              ? [for (final s in rawSegs) if (s is String && s.isNotEmpty) s]
              : const <String>[];
          _perm = _perm.receive(
            requestId: id,
            tool: frame['tool'] as String? ?? '',
            input: frame['input'],
            fullCommand: frame['fullCommand'] as String? ?? '',
            workspace: frame['workspace'] as String? ?? '',
            blockedSegments: segs,
            ruleLabel: frame['ruleLabel'] as String? ?? '',
            allowRoundEligible: frame['allowRoundEligible'] == true,
            alreadyWaiting: tab.state == 'waiting',
          );
          _anchor(before);
          setState(() {});
          return;
        }
        if (frame['type'] == 'queue') {
          setState(() => _queue = ChatQueueState.fromJson(frame));
          return;
        }
        if (frame['type'] == 'tasks') {
          final nextTasks = ChatTasksState.fromJson(frame);
          final visible = filterVisibleChatTasks(nextTasks.items);
          final sig = chatTasksSignature(nextTasks.runningCount, visible);
          setState(() {
            if (sig != _tasksDismissedSig) _tasksDismissedSig = '';
            if (nextTasks.runningCount == 0 && visible.isNotEmpty) {
              if (_tasksHadRunning || !_tasksUserToggled) {
                _tasksCollapsed = true;
                _tasksUserToggled = false;
              }
            } else if (nextTasks.runningCount > 0 && !_tasksHadRunning) {
              _tasksCollapsed = false;
              _tasksUserToggled = false;
            }
            _tasksHadRunning = nextTasks.runningCount > 0;
            _tasks = nextTasks;
          });
          return;
        }
        if (frame['type'] == 'todos') {
          // Go 端 chatStream 推送字段为 "todos"，兼容旧测试/回退键 "items"。
          final nextTodos = parseChatTodos(frame['todos'] ?? frame['items']);
          _todosAutoHideTimer?.cancel();
          final sig = chatTodosSignature(nextTodos);
          setState(() {
            if (nextTodos.isEmpty || sig != _todosDismissedSig) {
              _todosDismissedSig = '';
            }
            _todos = nextTodos;
          });
          if (nextTodos.isNotEmpty &&
              nextTodos.every((t) => t.status == 'completed')) {
            _todosAutoHideTimer = Timer(const Duration(seconds: 4), () {
              if (mounted && chatTodosSignature(_todos) == sig) {
                setState(() => _todosDismissedSig = sig);
              }
            });
          }
          return;
        }
        if (frame['type'] == 'status') {
          final text = frame['text'];
          final next = text is String && text.isNotEmpty ? text : null;
          if (next != _status) {
            final wasWorking = _showWorkingRow;
            final nextWorking =
                !_ended &&
                _rpc != null &&
                _visibleApproval() == null &&
                (agentStateOf(tab.state) == AgentState.working || next != null);
            final before = nextWorking != wasWorking ? _tail() : null;
            _status = next;
            _statusText.value = next;
            // 状态行已显示且仍在显示时仅局部刷新文字，避免每 500ms 重建整页与 SelectionArea；
            // 显隐翻转时使用修改前快照做滚动锚定，防止上滑翻历史时视口跳行。
            if (before != null) {
              _anchor(before);
              setState(() {});
            }
          }
          return;
        }
        if (frame['type'] == 'draft') {
          final more = frame['append'];
          if (more is String) {
            _draftBase += more;
            // 这一块已经换成正式回复、草稿藏着时，接着长也不再画
            if (_draft != null) _setDraft(_draftBase);
            return;
          }
          final text = frame['text'];
          _draftBase = text is String ? text : '';
          _setDraft(_draftBase.isNotEmpty ? _draftBase : null);
          return;
        }
        if (frame['type'] == 'end') {
          _draftBase = '';
          _setDraft(null);
          return;
        }
        final before = _tail();
        // 正式的回复到了，草稿让位；电脑那边也会跟着推空草稿，这里不等它
        if (frameHasReply(frame)) {
          _draft = null;
          _draftText.value = null;
        }
        // 人往上翻着看时不裁窗口：裁掉的正是在看的那段，展开的工具组也会跟着收起。回到底部的下一帧再裁；
        // 贴底滑窗上限对齐首屏 maxRaw=800，避免工具密集会话收到单条 appended 被硬截回 40 条后与 480px 预加载阈值形成裁窗重拉循环。
        final atBottom = !_scroll.hasClients || _scroll.position.pixels <= 80;
        final prevEchoCount = _echoes.items.length;
        final prevLastUser = _lastUserMessageKey();
        _window.applyFrame(frame, limit: atBottom ? 800 : 0);
        _windowVersion++;
        _echoes.reconcile(_window.messages);
        if (_echoes.items.length < prevEchoCount ||
            _lastUserMessageKey() != prevLastUser) {
          // 会话流已推进新的用户消息或对账消除回显，失效此前 unknown 重试 ID。
          _retryRequestIds.remove(_session);
        }
        _anchor(before);
        setState(() {});
        _loadEarlierIfAtTop();
      }, onError: (Object _) => dropPrevious(), onDone: dropPrevious);
    } catch (error) {
      dropPrevious();
      if (gen != _openGen || _gone) return;
      _subscribedSession = null;
      if (mounted) setState(() => _notice = friendlyError(error, context.l10n));
    }
  }

  void _receiveTabs(Map<String, Object?> frame) {
    final nextTabs = tabsFromFrame(widget.tab.worktreeId, frame);
    if (nextTabs == null) return;
    final before = _tail();
    final identity = _session;
    final next = nextTabs
        .where((t) => t.terminalId == widget.tab.terminalId)
        .firstOrNull;
    final effectiveNext = (next != null && widget.tab.unlisted)
        ? next.withUnlisted()
        : next;
    final nextEnded = effectiveNext != null
        ? effectiveNext.parked
        : !widget.tab.unlisted;
    if (nextEnded && _ended) {
      if (effectiveNext != null) _tab = effectiveNext;
      setState(() {});
      return;
    }
    final prevState = tab.state;
    _ended = nextEnded;
    if (effectiveNext != null) _tab = effectiveNext;
    if (_session != identity) {
      _switchSession(identity);
    } else {
      _perm = _perm.observe(waiting: tab.state == 'waiting' && !_ended);
      if (prevState != tab.state) {
        unawaited(_refreshContext());
      }
      _anchor(before);
    }
    setState(() {});
  }

  void _switchSession((String?, String?) previous) {
    // 切换时先让旧流和仍在等待的发送、翻页失效，再读取新会话。
    _openGen++;
    _sessionEpoch++;
    _subscribedSession = null;
    final sending = _submissions[previous]?.attachments;
    final unsentAttachments = [
      for (final item in _attachments)
        if (!(sending?.contains(item) ?? false)) item,
    ];
    if (_input.text.isNotEmpty || unsentAttachments.isNotEmpty) {
      _inputDrafts[previous] = (
        caption: _input.text,
        attachments: unsentAttachments,
      );
    }
    final saved = _inputDrafts.remove(_session);
    _setInputProgrammatically(() {
      _input.text = saved?.caption ?? '';
    });
    _attachments
      ..clear()
      ..addAll((saved?.attachments ?? const []).map(_rehydrateAttachment));
    _attachmentSeq = _attachments.fold<int>(
      0,
      (m, a) => (a.refNumber ?? 0) > m ? a.refNumber! : m,
    );
    _persistDraft();
    _uploaded.clear();
    _window = ChatWindow();
    _windowVersion++;
    _echoes = LocalEchoes();
    _perm = const LivePermission();
    _queue = const ChatQueueState();
    _queueCollapsed = false;
    _queueBusyIds.clear();
    _queueResuming = false;
    _stopping = false;
    _tasks = const ChatTasksState();
    _tasksCollapsed = false;
    _tasksUserToggled = false;
    _tasksHadRunning = false;
    _tasksDismissedSig = '';
    _todos = const [];
    _todosCollapsed = false;
    _todosDismissedSig = '';
    _todosAutoHideTimer?.cancel();
    _contextBreakdown = null;
    _status = _draft = _notice = null;
    _statusText.value = null;
    _draftText.value = null;
    _draftBase = '';
    _newBelow = _stick = _loadingEarlier = _earlierFailed = false;
    _earlierRetryAt = null;
    _autoBackfillPages = 0;
    _sending = _submissions.containsKey(_session);
    _upload = _attach = null;
    _attachRuns = 0;
    _noticeTimer?.cancel();
    _jumpToLatest();
    _scheduleOpen();
  }

  /// 倒序列表打开就停在最新一条。自己刚发的话无条件回到底部。
  void _jumpToLatest() {
    _newBelow = false;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      if (_scroll.hasClients && _scroll.position.pixels != 0) {
        _scroll.jumpTo(0);
      }
      if (_newBelow) setState(() => _newBelow = false);
    });
  }

  /// 内容不满一屏时没有滚动事件，看完一页如果还贴着顶部就继续往前读；
  /// 单次无滚动自动补页封顶 2 页，避免极端万步单轮工具折叠后一次性拉爆内存。
  void _loadEarlierIfAtTop() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted ||
          !_scroll.hasClients ||
          _loadingEarlier ||
          _autoBackfillPages >= 2) {
        return;
      }
      if (nearEarliest(_scroll.position)) {
        _autoBackfillPages++;
        unawaited(_loadEarlier());
      }
    });
  }

  Future<void> _loadEarlier({bool manual = false}) async {
    final before = _window.beforeOffset;
    if (_loadingEarlier ||
        !_window.hasMore ||
        before == null ||
        !tab.eligible) {
      return;
    }
    if (!manual &&
        _earlierRetryAt != null &&
        DateTime.now().isBefore(_earlierRetryAt!)) {
      return;
    }
    if (manual) {
      _earlierRetryAt = null;
      _autoBackfillPages = 0;
    }
    final epoch = _sessionEpoch;
    setState(() {
      _loadingEarlier = true;
      _earlierFailed = false;
    });
    try {
      final current = _rpc;
      if (current == null) return;
      final page = await current.call('nativeChat.readSession', {
        'agent': tab.agent,
        'sessionId': tab.sessionId,
        if (tab.transcriptPath != null) 'transcriptPath': tab.transcriptPath,
        'limit': 40,
        'units': 60,
        'maxRaw': 600,
        'alignTurn': true,
        'beforeOffset': before,
      });
      if (!_isCurrent(epoch) || !identical(current, _rpc)) return;
      // 更早的消息加在倒序列表的尾部（视觉顶部）。底部偏移是 0，已有下标不变，不用挪像素。
      final beforeCount = _window.messages.length;
      final tail = _tail();
      _window.applyOlderPage(page);
      _windowVersion++;
      _earlierFailed = false;
      _earlierRetryAt = null;
      _anchor(tail);
      setState(() {});
      if (_window.messages.length > beforeCount) _loadEarlierIfAtTop();
    } catch (error) {
      if (_isCurrent(epoch)) {
        _earlierRetryAt = DateTime.now().add(const Duration(seconds: 3));
        setState(() {
          _earlierFailed = true;
          _notice = friendlyError(error, context.l10n);
        });
      }
    } finally {
      if (_isCurrent(epoch)) setState(() => _loadingEarlier = false);
    }
  }

  bool _isCurrent(int epoch) => mounted && epoch == _sessionEpoch;

  Future<void> _openSnippets() async {
    if (_ended || _sending) return;
    final picked = await showSnippetsSheet(
      context,
      model: widget.model,
      allowSend: _rpc != null && !_ended && tab.eligible,
    );
    if (!mounted || _ended || picked == null) return;
    final clean = sanitizeSnippetForTerminal(picked.text);
    if (clean.isEmpty) return;
    if (!picked.send) {
      final sel = _input.selection;
      final cur = _input.text;
      final start = sel.isValid ? sel.start.clamp(0, cur.length) : cur.length;
      final end = sel.isValid ? sel.end.clamp(start, cur.length) : cur.length;
      final nextText = cur.replaceRange(start, end, clean);
      _input.value = TextEditingValue(
        text: nextText,
        selection: TextSelection.collapsed(offset: start + clean.length),
      );
      setState(() {});
      return;
    }
    final l = context.l10n;
    if (_visibleApproval() != null ||
        agentStateOf(tab.state) == AgentState.waiting) {
      _flash(l.snippetsAgentWaiting);
      return;
    }
    final epoch = _sessionEpoch;
    _clearCompletedDocksOnSend();
    setState(() => _sending = true);
    try {
      await _send(clean, enter: true, epoch: epoch);
    } finally {
      if (_isCurrent(epoch)) setState(() => _sending = false);
    }
  }

  Future<SendOutcome> _send(
    String text, {
    List<List<int>>? keys,
    String? requestId,
    required bool enter,
    required int epoch,
  }) async {
    if (!_isCurrent(epoch) || !tab.eligible || _ended) {
      return SendOutcome.refused;
    }
    final current = _rpc;
    if (current == null) return SendOutcome.unknown;
    final l = context.l10n;
    final outcome = await sendTerminal(
      current,
      terminal: tab.terminalId,
      text: text,
      keys: keys,
      expectedSessionId: tab.sessionId,
      requireSessionGuard: tab.agent == 'antigravity',
      requestId: requestId,
      enter: enter,
    );
    if (!_isCurrent(epoch)) return outcome;
    final note = sendOutcomeText(l, outcome);
    _flash(note.isEmpty ? null : note);
    return outcome;
  }

  String _submissionSignature(String text, List<List<int>>? keys) {
    final keySig = keys == null ? '' : keys.map(base64Encode).join('\x1f');
    return '${tab.terminalId}\x00${tab.sessionId ?? ''}\x00$text\x00$keySig';
  }

  int get _imageCount =>
      _attachments.where((a) => a.isImage && a.bytes != null).length;

  void _addImages(List<Uint8List> images, {List<String>? names}) {
    if (!mounted || images.isEmpty) return;
    _retryRequestIds.remove(_session);
    final room = maxChatImages - _imageCount;
    if (room > 0) {
      final take = images.length < room ? images.length : room;
      setState(() {
        for (var i = 0; i < take; i++) {
          final bytes = images[i];
          final name = names != null && i < names.length ? names[i] : '';
          _attachments.add(
            ComposerAttachment(
              name: name,
              bytes: bytes,
              sizeBytes: bytes.length,
              isImage: true,
              refNumber: _nextAttachmentRef(),
            ),
          );
        }
      });
      _persistDraft();
    }
    if (images.length > room) {
      _flash(context.l10n.chatImageLimit(maxChatImages));
    }
  }

  /// 视频和「文件」里的选了就传到电脑上，传完放进输入胶囊顶部托盘，不再把长路径直接塞进正文；
  /// 发送时再按托盘顺序拼装路径交给 agent。相册照片仍先预览、发送时再传。
  Future<void> _attachFiles(List<XFile> files) async {
    if (files.isEmpty || _rpc == null) return;
    final epoch = _sessionEpoch;
    final origin = _session;
    final uploaded = <ComposerAttachment>[];
    var previewBudget = maxTrayPreviewBytes - trayPreviewBytes(_attachments);
    _attachRuns++;
    try {
      for (final (i, file) in files.indexed) {
        if (!_isCurrent(epoch)) return;
        setState(() => _attach = (i, files.length, 0));
        final path =
            // 每份开始时取当前连接：选了几份、传第一份时换了连接，后面的走新连接
            await uploadOnCurrent(
              () => _isCurrent(epoch) ? _rpc : null,
              (rpc) => uploadFile(
                rpc,
                file,
                onProgress: (done) {
                  if (_isCurrent(epoch)) {
                    setState(() => _attach = (i, files.length, done));
                  }
                },
              ),
            );
        if (!mounted) return;
        final displayName = uploadName(file.name);
        final isImg = isImageFile(displayName);
        final preview = isImg && _isCurrent(epoch)
            ? await readImagePreviewBytes(file, remainingBudget: previewBudget)
            : null;
        if (preview != null) previewBudget -= preview.length;
        int? sizeBytes;
        try {
          sizeBytes = await file.length();
        } catch (_) {}
        final att = ComposerAttachment(
          name: displayName,
          bytes: preview,
          remotePath: path,
          localPath: file.path.isNotEmpty ? file.path : null,
          sizeBytes: sizeBytes,
          isImage: isImg,
          refNumber: _isCurrent(epoch)
              ? _nextAttachmentRef(hasPending: uploaded.isNotEmpty)
              : null,
        );
        _localFiles[att] = file;
        uploaded.add(att);
      }
    } finally {
      // 中间某个传失败了，已经传上去的几个照样保留；若中途切了会话，写回原会话草稿避免静默丢附件
      if (_isCurrent(epoch)) {
        _attachRuns--;
        if (_attachRuns == 0) setState(() => _attach = null);
        if (uploaded.isNotEmpty) {
          _retryRequestIds.remove(_session);
          setState(() => _attachments.addAll(uploaded));
          _persistDraft();
        }
      } else if (mounted && uploaded.isNotEmpty) {
        final prev = _inputDrafts[origin];
        _inputDrafts[origin] = (
          caption: prev?.caption ?? '',
          attachments: [...?prev?.attachments, ...uploaded],
        );
        _retryRequestIds.remove(origin);
      }
    }
  }

  void _insertText(String text) {
    final value = _input.value;
    final selection = value.selection;
    final start = selection.isValid ? selection.start : value.text.length;
    final end = selection.isValid ? selection.end : value.text.length;
    final next = value.text.replaceRange(start, end, text);
    _input.value = TextEditingValue(
      text: next,
      selection: TextSelection.collapsed(offset: start + text.length),
    );
    setState(() {});
  }

  void _insertSpacedToken(String token) {
    final sel = _input.selection;
    final merged = insertPathDraft(
      current: _input.text,
      start: sel.isValid ? sel.start : _input.text.length,
      end: sel.isValid ? sel.end : _input.text.length,
      path: token,
    );
    _input.value = TextEditingValue(
      text: merged.text,
      selection: TextSelection.collapsed(offset: merged.cursor),
    );
    setState(() {});
  }

  Future<void> _onTapAttachment(int index) async {
    if (index < 0 || index >= _attachments.length || _sending) return;
    final epoch = _sessionEpoch;
    final item = _attachments[index];
    final action = await showComposerAttachmentSheet(
      context,
      attachment: item,
      index: index,
    );
    if (!mounted || action == null) return;
    if (action == ComposerAttachmentAction.copyPath) {
      final path = item.remotePath;
      if (path == null || path.isEmpty) return;
      await Clipboard.setData(ClipboardData(text: path));
      if (mounted) _flash(context.l10n.composerPathCopied);
      return;
    }
    if (!_isCurrent(epoch) || _sending || _ended || !tab.eligible) return;
    final liveIndex = _attachments.indexOf(item);
    if (liveIndex < 0) return;
    switch (action) {
      case ComposerAttachmentAction.insertRef:
        _insertSpacedToken('#${item.resolvedRef(liveIndex)}');
      case ComposerAttachmentAction.insertPath:
        final path = item.remotePath;
        if (path == null || path.isEmpty) return;
        setState(() {
          _retryRequestIds.remove(_session);
          final removed = _attachments.removeAt(liveIndex);
          if (removed.bytes != null) _uploaded.remove(removed.bytes);
        });
        _insertSpacedToken(shellPath(path));
        _persistDraft();
      case ComposerAttachmentAction.remove:
        setState(() {
          _retryRequestIds.remove(_session);
          final removed = _attachments.removeAt(liveIndex);
          if (removed.bytes != null) _uploaded.remove(removed.bytes);
        });
        _persistDraft();
      case ComposerAttachmentAction.copyPath:
        break;
    }
  }

  /// 文字插进输入框，图片加进待发列表。两边都没有就告诉用户。
  Future<void> _pasteClipboard() async {
    if (_sending) return;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    try {
      final paste = await readClipboardPaste();
      if (!_isCurrent(epoch)) return;
      if (paste.isText) {
        _insertText(paste.text!);
        return;
      }
      if (paste.isImage) {
        _addImages([paste.image!]);
        return;
      }
      _flash(l.chatClipboardEmpty);
    } catch (error) {
      if (_isCurrent(epoch)) _flash(friendlyError(error, l));
    }
  }

  void _onContentInserted(KeyboardInsertedContent content) {
    final data = content.data;
    if (data == null ||
        data.isEmpty ||
        !content.mimeType.startsWith('image/')) {
      return;
    }
    _addImages([data]);
  }

  Future<void> _pickImage() async {
    if (_rpc == null || _sending) return;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    try {
      final ask = await askImageSource(context);
      if (ask == null || !_isCurrent(epoch)) return;
      switch (ask) {
        case ImageAsk.gallery:
          final picked = await pickGalleryMedia();
          final images = <Uint8List>[];
          final imageNames = <String>[];
          final others = <XFile>[];
          final room = (maxChatImages - _imageCount).clamp(0, maxChatImages);
          var overflowImages = false;
          for (final file in picked) {
            if (isImageFile(file.name)) {
              if (images.length < room) {
                images.add(await file.readAsBytes());
                imageNames.add(uploadName(file.name));
              } else {
                overflowImages = true;
              }
            } else {
              others.add(file);
            }
          }
          if (_isCurrent(epoch)) {
            _addImages(images, names: imageNames);
            if (overflowImages) _flash(l.chatImageLimit(maxChatImages));
            await _attachFiles(others);
          }
        case ImageAsk.camera:
          final one = await pickOneImage(ImageSource.camera);
          if (one != null && _isCurrent(epoch)) _addImages([one]);
        case ImageAsk.clipboard:
          await _pasteClipboard();
        case ImageAsk.files:
          final files = await openFiles();
          if (files.isNotEmpty && _isCurrent(epoch)) await _attachFiles(files);
      }
    } catch (error) {
      if (_isCurrent(epoch)) _flash(friendlyError(error, l));
    }
  }

  /// 新发消息时清理已归档/近期已结束的完成任务胶囊与全部完成的 Todo 栏。
  void _clearCompletedDocksOnSend() {
    final visibleTasks = filterVisibleChatTasks(_tasks.items);
    if (_tasks.runningCount == 0 && visibleTasks.isNotEmpty) {
      _tasksDismissedSig = chatTasksSignature(0, visibleTasks);
    }
    if (_todos.isNotEmpty && _todos.every((t) => t.status == 'completed')) {
      _todosAutoHideTimer?.cancel();
      _todosDismissedSig = chatTodosSignature(_todos);
    }
  }

  bool get _contextApplicable =>
      tab.eligible &&
      const {
        'claude',
        'codex',
        'antigravity',
        'opencode',
        'grok',
      }.contains(tab.agent);

  Future<void> _refreshContext() async {
    final rpc = _rpc;
    if (rpc == null || !_contextApplicable || _ended) return;
    final epoch = _sessionEpoch;
    final allowExtras =
        !_chatExtrasUnsupported &&
        (widget.model.hostStatus == null || widget.model.supportsChatExtras);
    try {
      final bd = await readChatContextWithFallback(
        rpc,
        allowExtras: allowExtras,
        terminalId: tab.terminalId,
        agent: tab.agent,
        sessionId: tab.sessionId,
        transcriptPath: tab.transcriptPath,
      );
      if (!_isCurrent(epoch) || !identical(rpc, _rpc)) return;
      if (bd != null && bd.known) {
        setState(() => _contextBreakdown = bd);
      }
    } on RpcException catch (e) {
      if (e.missingMethod && _isCurrent(epoch)) {
        _chatExtrasUnsupported = true;
      }
    } catch (_) {
      // 网络波动忽略，下轮再刷
    }
  }

  Future<void> _openContextSheet() async {
    if (!_contextApplicable || _ended) return;
    final l = context.l10n;
    final currentTab = tab;
    await showChatContextBreakdownSheet(
      context,
      model: widget.model,
      terminalId: currentTab.terminalId,
      agent: currentTab.agent,
      sessionId: currentTab.sessionId,
      transcriptPath: currentTab.transcriptPath,
      initial: _contextBreakdown,
      onCompact: _rpc == null || _ended
          ? null
          : () async {
              final rpc = _rpc;
              if (rpc == null) return;
              final outcome = await sendAgentCommand((raw) async {
                if (!mounted ||
                    tab.sessionId != currentTab.sessionId ||
                    tab.terminalId != currentTab.terminalId ||
                    !identical(rpc, _rpc)) {
                  return SendOutcome.refused;
                }
                return sendTerminal(
                  rpc,
                  terminal: currentTab.terminalId,
                  expectedSessionId: currentTab.sessionId,
                  requireSessionGuard: currentTab.agent == 'antigravity',
                  raw: raw,
                  enter: false,
                );
              }, '/compact');
              final note = sendOutcomeText(l, outcome);
              if (mounted && note.isNotEmpty) _flash(note);
            },
    );
    if (mounted) unawaited(_refreshContext());
  }

  /// 直接软停当前运行中的活跃会话（无确认弹框）：grok 发 Ctrl-C，其余发 Escape。
  Future<void> _softStop() async {
    final current = _rpc;
    if (current == null || _stopping || _ended || !tab.eligible) return;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    setState(() => _stopping = true);
    try {
      final outcome = await sendTerminal(
        current,
        terminal: tab.terminalId,
        keys: [softStopKeyBytes(tab.agent)],
        expectedSessionId: tab.sessionId,
        requireSessionGuard: tab.agent == 'antigravity',
        enter: false,
      );
      if (!_isCurrent(epoch)) return;
      final note = sendOutcomeText(l, outcome);
      if (note.isNotEmpty) _flash(note);
    } catch (error) {
      if (_isCurrent(epoch)) _flash(friendlyError(error, l));
    } finally {
      if (_isCurrent(epoch)) setState(() => _stopping = false);
    }
  }

  Future<void> _queueSendNow(ChatQueueItem item) async {
    final rpc = _rpc;
    if (rpc == null || _ended || _queueBusyIds.contains(item.id)) return;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    setState(() => _queueBusyIds.add(item.id));
    try {
      final res = await rpc.call('session.chat.queue.sendNow', {
        'terminal': tab.terminalId,
        'itemId': item.id,
        'expectedSessionId': ?tab.sessionId,
      });
      if (!_isCurrent(epoch)) return;
      if (res['queue'] is Map) {
        setState(
          () => _queue = ChatQueueState.fromJson(
            (res['queue']! as Map).cast<String, Object?>(),
          ),
        );
      }
    } catch (error) {
      if (_isCurrent(epoch)) _flash(friendlyError(error, l));
    } finally {
      if (_isCurrent(epoch)) setState(() => _queueBusyIds.remove(item.id));
    }
  }

  Future<void> _queueRemove(ChatQueueItem item) async {
    final rpc = _rpc;
    if (rpc == null || _ended || _queueBusyIds.contains(item.id)) return;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    setState(() => _queueBusyIds.add(item.id));
    try {
      final res = await rpc.call('session.chat.queue.remove', {
        'terminal': tab.terminalId,
        'itemId': item.id,
        'skipCleanup': false,
        'expectedSessionId': ?tab.sessionId,
      });
      if (!_isCurrent(epoch)) return;
      if (res['queue'] is Map) {
        setState(
          () => _queue = ChatQueueState.fromJson(
            (res['queue']! as Map).cast<String, Object?>(),
          ),
        );
      }
    } catch (error) {
      if (_isCurrent(epoch)) _flash(friendlyError(error, l));
    } finally {
      if (_isCurrent(epoch)) setState(() => _queueBusyIds.remove(item.id));
    }
  }

  /// 召回排队消息回输入框（skipCleanup: true），完整保留全部图片与非图片附件 handle/imageRef 供免重传再入队。
  Future<void> _queueRecall(ChatQueueItem item) async {
    final rpc = _rpc;
    if (rpc == null || _ended || _queueBusyIds.contains(item.id)) return;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    setState(() => _queueBusyIds.add(item.id));
    try {
      final res = await rpc.call('session.chat.queue.remove', {
        'terminal': tab.terminalId,
        'itemId': item.id,
        'skipCleanup': true,
        'expectedSessionId': ?tab.sessionId,
      });
      if (!_isCurrent(epoch)) return;
      final removed = res['removed'] is Map
          ? ChatQueueItem.fromJson(
              (res['removed']! as Map).cast<String, Object?>(),
            )
          : item;
      final recalledText = removed.caption.isNotEmpty
          ? removed.caption
          : removed.rawText;
      final mergedText = [
        if (recalledText.isNotEmpty) recalledText,
        if (_input.text.isNotEmpty) _input.text,
      ].join('\n');
      final terminalId = tab.terminalId;
      final agent = tab.agent;
      final sessionId = tab.sessionId;
      final restoredAtts = <ComposerAttachment>[
        for (final att in removed.attachments)
          ComposerAttachment(
            name: att.name,
            isImage: att.isImage,
            queueHandle: att.handle.isNotEmpty ? att.handle : null,
            queueImageRef: att.imageRef.isNotEmpty ? att.imageRef : null,
            thumbKey: att.isImage && att.effectiveHandle.isNotEmpty
                ? 'qimg:${att.imageRef.isNotEmpty ? att.imageRef : att.effectiveHandle}'
                : null,
            loadThumb: att.isImage && att.effectiveHandle.isNotEmpty
                ? () async {
                    final img = await _imageCache.load(
                      handle: att.imageRef.isNotEmpty
                          ? att.imageRef
                          : att.effectiveHandle,
                      terminal: terminalId,
                      agent: agent,
                      sessionId: sessionId,
                      maxPx: 256,
                    );
                    return img?.bytes;
                  }
                : null,
            refNumber: _nextAttachmentRef(),
          ),
      ];
      setState(() {
        if (res['queue'] is Map) {
          _queue = ChatQueueState.fromJson(
            (res['queue']! as Map).cast<String, Object?>(),
          );
        }
        _setInputProgrammatically(() {
          _input.value = TextEditingValue(
            text: mergedText,
            selection: TextSelection.collapsed(offset: mergedText.length),
          );
        });
        if (restoredAtts.isNotEmpty) {
          _attachments.insertAll(0, restoredAtts);
        }
      });
      _retryRequestIds.remove(_session);
      _persistDraft();
      _focus.requestFocus();
    } catch (error) {
      if (_isCurrent(epoch)) _flash(friendlyError(error, l));
    } finally {
      if (_isCurrent(epoch)) setState(() => _queueBusyIds.remove(item.id));
    }
  }

  Future<void> _queueResume() async {
    final rpc = _rpc;
    if (rpc == null || _ended || _queueResuming) return;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    setState(() => _queueResuming = true);
    try {
      final res = await rpc.call('session.chat.queue.resume', {
        'terminal': tab.terminalId,
        'expectedSessionId': ?tab.sessionId,
      });
      if (!_isCurrent(epoch)) return;
      if (res['queue'] is Map) {
        setState(
          () => _queue = ChatQueueState.fromJson(
            (res['queue']! as Map).cast<String, Object?>(),
          ),
        );
      }
    } catch (error) {
      if (_isCurrent(epoch)) _flash(friendlyError(error, l));
    } finally {
      if (_isCurrent(epoch)) setState(() => _queueResuming = false);
    }
  }

  Future<void> _openQueueThumbLightbox(ChatQueueItem item, int imgIndex) async {
    final imgAtts = <(int, ChatQueueAttachment)>[
      for (var i = 0; i < item.attachments.length; i++)
        if (item.attachments[i].isImage &&
            item.attachments[i].effectiveHandle.isNotEmpty)
          (i, item.attachments[i]),
    ];
    if (imgAtts.isEmpty) return;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    final terminalId = tab.terminalId;
    final agent = tab.agent;
    final sessionId = tab.sessionId;
    final origIndices = [for (final pair in imgAtts) pair.$1];
    await showChatImageLightbox(
      context,
      initialIndex: imgIndex.clamp(0, imgAtts.length - 1),
      images: [
        for (final (_, att) in imgAtts)
          ChatLightboxImage(
            label: att.name,
            loadFull: () async {
              final img = await _imageCache.load(
                handle: att.imageRef.isNotEmpty
                    ? att.imageRef
                    : att.effectiveHandle,
                terminal: terminalId,
                agent: agent,
                sessionId: sessionId,
                maxPx: 2048,
              );
              return img?.bytes;
            },
          ),
      ],
      onDelete: _ended || _rpc == null
          ? null
          : (idx) async {
              if (!_isCurrent(epoch) || idx < 0 || idx >= origIndices.length) {
                return false;
              }
              final rpc = _rpc;
              if (rpc == null) return false;
              final attIdx = origIndices[idx];
              try {
                final res = await rpc.call('session.chat.queue.remove', {
                  'terminal': terminalId,
                  'itemId': item.id,
                  'attachmentIndex': attIdx,
                  'skipCleanup': false,
                  'expectedSessionId': ?sessionId,
                });
                if (!_isCurrent(epoch)) return false;
                origIndices.removeAt(idx);
                for (var k = idx; k < origIndices.length; k++) {
                  origIndices[k] -= 1;
                }
                if (res['queue'] is Map) {
                  setState(
                    () => _queue = ChatQueueState.fromJson(
                      (res['queue']! as Map).cast<String, Object?>(),
                    ),
                  );
                }
                return true;
              } catch (error) {
                if (_isCurrent(epoch)) _flash(friendlyError(error, l));
                return false;
              }
            },
    );
  }

  /// 忙碌、暂停、队列非空或携带召回句柄时走 `session.chat.queue.enqueue`；
  /// 遇老版本常驻进程 `method_not_found` 时，若无召回句柄则自动降级回既有即时发送。
  Future<void> _submit() async {
    final current = _rpc;
    final attachments = List<ComposerAttachment>.from(_attachments);
    final caption = _input.text;
    if (current == null || _sending || !tab.eligible || _ended) return;
    if (caption.trim().isEmpty && attachments.isEmpty) return;
    final l = context.l10n;
    _clearCompletedDocksOnSend();
    final hasRecalled = attachments.any((a) => a.isRecalledQueue);
    final shouldQueue =
        _working || _queue.paused || _queue.items.isNotEmpty || hasRecalled;
    final supportsQueue =
        !_chatQueueUnsupported &&
        (widget.model.hostStatus == null || widget.model.supportsChatQueue);
    if (shouldQueue) {
      if (!supportsQueue) {
        if (hasRecalled) {
          _flash(l.chatQueueRecalledOldDesktop);
          return;
        }
      } else {
        final fallback = await _submitQueue(
          caption,
          attachments,
          hasRecalled: hasRecalled,
        );
        if (!fallback) return;
        if (hasRecalled) {
          _flash(l.chatQueueRecalledOldDesktop);
          return;
        }
      }
    }
    await _submitImmediate(caption, attachments);
  }

  String _queueSubmissionSignature(
    String caption,
    List<ComposerAttachment> attachments,
  ) {
    final attKeys = [
      for (final a in attachments)
        '${a.queueHandle ?? ''}|${a.queueImageRef ?? ''}|${a.localPath ?? ''}|${a.remotePath ?? ''}|${a.name}|${a.bytes?.length ?? a.sizeBytes ?? 0}|${a.isImage ? 1 : 0}',
    ].join('\x1f');
    return 'queue\x00${tab.terminalId}\x00${tab.sessionId ?? ''}\x00$caption\x00$attKeys';
  }

  bool _isQueueErrorUnknown(Object error) {
    if (error is TimeoutException) return true;
    if (error is RpcException) {
      if (const {
        'closed',
        'timeout',
        'internal_error',
        'outcome_unknown',
      }.contains(error.code)) {
        return true;
      }
      final data = error.data;
      if (data is Map && data['unknown'] == true) return true;
    }
    return false;
  }

  /// 通过 `session.chat.queue.enqueue` 入队；返回 `true` 仅表示远端返回 `method_not_found` 需降级即时发送。
  Future<bool> _submitQueue(
    String caption,
    List<ComposerAttachment> attachments, {
    required bool hasRecalled,
  }) async {
    final session = _session;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    final queueSig = _queueSubmissionSignature(caption, attachments);
    final prevRetry = _retryRequestIds[session];
    final requestId = (prevRetry != null && prevRetry.signature == queueSig)
        ? prevRetry.requestId
        : 'q-${DateTime.now().microsecondsSinceEpoch}-${_reqSeq++}';
    final pendingUploadCount = attachments
        .where((a) => !a.isRecalledQueue)
        .length;
    _stick = true;
    setState(() {
      _sending = true;
      _submissions[session] = (caption: caption, attachments: attachments);
      _setInputProgrammatically(_input.clear);
      if (pendingUploadCount > 0) _upload = (0, pendingUploadCount, 0);
    });
    _persistDraft();
    _jumpToLatest();
    var accepted = false;
    var needsFallback = false;
    var enqueueSent = false;
    try {
      final attPayloads = <Map<String, Object?>>[];
      var uploadIdx = 0;
      for (final item in attachments) {
        if (!_isCurrent(epoch)) return false;
        if (item.isRecalledQueue) {
          attPayloads.add({
            if (item.queueHandle != null && item.queueHandle!.isNotEmpty)
              'handle': item.queueHandle,
            if (item.queueImageRef != null && item.queueImageRef!.isNotEmpty)
              'imageRef': item.queueImageRef,
            if (item.name.isNotEmpty) 'name': item.name,
            'isImage': item.isImage,
          });
          continue;
        }
        final idx = uploadIdx++;
        setState(() => _upload = (idx, pendingUploadCount, 0));
        final staged = await uploadOnCurrent(
          () => _isCurrent(epoch) ? _rpc : null,
          (rpc) {
            if (item.bytes != null) {
              return uploadChatQueueBytes(
                rpc,
                name: item.name.isNotEmpty
                    ? item.name
                    : (item.isImage ? 'image.png' : 'attachment.bin'),
                bytes: item.bytes!,
                onProgress: (done) {
                  if (_isCurrent(epoch)) {
                    setState(() => _upload = (idx, pendingUploadCount, done));
                  }
                },
              );
            }
            final file =
                _localFiles[item] ??
                (item.localPath != null && item.localPath!.isNotEmpty
                    ? XFile(item.localPath!, name: item.name)
                    : null);
            if (file != null) {
              return uploadChatQueueFile(
                rpc,
                file,
                name: item.name.isNotEmpty ? item.name : uploadName(file.name),
                onProgress: (done) {
                  if (_isCurrent(epoch)) {
                    setState(() => _upload = (idx, pendingUploadCount, done));
                  }
                },
              );
            }
            throw RpcException('bad_request', 'attachment data unavailable');
          },
        );
        if (!_isCurrent(epoch)) return false;
        attPayloads.add({
          'staged': staged,
          if (item.name.isNotEmpty) 'name': item.name,
          'isImage': item.isImage,
        });
      }
      if (!_isCurrent(epoch)) return false;
      setState(() => _upload = null);
      final rpc = _rpc;
      if (rpc == null) throw RpcException('closed', 'connection closed');
      enqueueSent = true;
      final res = await rpc.call('session.chat.queue.enqueue', {
        'terminal': tab.terminalId,
        if (caption.isNotEmpty) 'rawText': caption,
        if (caption.isNotEmpty) 'text': caption,
        if (caption.isNotEmpty) 'caption': caption,
        if (attPayloads.isNotEmpty) 'attachments': attPayloads,
        'expectedSessionId': ?tab.sessionId,
        'requestId': requestId,
      });
      if (!_isCurrent(epoch)) return false;
      if (res['queue'] is Map) {
        _queue = ChatQueueState.fromJson(
          (res['queue']! as Map).cast<String, Object?>(),
        );
      }
      _retryRequestIds.remove(session);
      accepted = true;
    } on RpcException catch (e) {
      if (e.missingMethod) {
        _chatQueueUnsupported = true;
        _retryRequestIds.remove(session);
        needsFallback = true;
      } else {
        if (enqueueSent && _isQueueErrorUnknown(e)) {
          _retryRequestIds[session] = (
            signature: queueSig,
            requestId: requestId,
          );
        } else {
          _retryRequestIds.remove(session);
        }
        if (_isCurrent(epoch)) _flash(friendlyError(e, l));
      }
    } catch (error) {
      if (enqueueSent && _isQueueErrorUnknown(error)) {
        _retryRequestIds[session] = (signature: queueSig, requestId: requestId);
      } else {
        _retryRequestIds.remove(session);
      }
      if (_isCurrent(epoch)) _flash(friendlyError(error, l));
    } finally {
      _settleSubmission(session, accepted, null);
    }
    return needsFallback;
  }

  /// 有未上传图片就按顺序上传，等所有附件路径就绪后随正文提交。任何一张上传失败，恢复原草稿。
  Future<void> _submitImmediate(
    String caption,
    List<ComposerAttachment> attachments,
  ) async {
    final current = _rpc;
    if (current == null || _sending || !tab.eligible || _ended) return;
    if (caption.trim().isEmpty && attachments.isEmpty) return;
    final session = _session;
    final epoch = _sessionEpoch;
    final l = context.l10n;
    final pendingImages = [
      for (final a in attachments)
        if (a.remotePath == null && a.bytes != null) a,
    ];
    // 斜杠命令 agent 不记成用户消息，等不到对应的那条，不先画
    // 自己发的话无条件回到底部，不设保持位置：它晚一帧生效，会把刚贴底的画面拉回去
    final echo = caption.trimLeft().startsWith('/') && attachments.isEmpty
        ? null
        : _echoes.add(
            caption.trim(),
            images: attachments.length,
            allImages: attachments.every((a) => a.isImage),
          );
    _stick = true;
    setState(() {
      _sending = true;
      _submissions[session] = (caption: caption, attachments: attachments);
      // 输入框马上清空，话先画在对话末尾；没发出去再放回来
      _setInputProgrammatically(_input.clear);
      if (pendingImages.isNotEmpty) _upload = (0, pendingImages.length, 0);
    });
    _persistDraft();
    _jumpToLatest();
    var accepted = false;
    try {
      var text = caption;
      List<List<int>>? keys;
      if (attachments.isNotEmpty) {
        var uploadIndex = 0;
        final paths = <String>[];
        for (final item in attachments) {
          if (!_isCurrent(epoch)) return;
          var path = item.remotePath;
          if (path == null && item.bytes != null) {
            final idx = uploadIndex++;
            setState(() => _upload = (idx, pendingImages.length, 0));
            path =
                _uploaded[item.bytes!] ??
                await uploadOnCurrent(
                  () => _isCurrent(epoch) ? _rpc : null,
                  (rpc) => uploadImage(
                    rpc,
                    item.bytes!,
                    onProgress: (done) {
                      if (_isCurrent(epoch)) {
                        setState(
                          () => _upload = (idx, pendingImages.length, done),
                        );
                      }
                    },
                  ),
                );
            if (!_isCurrent(epoch)) return;
            _uploaded[item.bytes!] = path;
            item.remotePath = path;
          }
          if (path != null && path.isNotEmpty) paths.add(path);
        }
        setState(() => _upload = null);
        if (tab.agent == 'antigravity') {
          keys = antigravityImageKeys(
            caption,
            paths,
            imageOnlyCaption: attachments.every((a) => a.isImage)
                ? l.chatImageCount(attachments.length)
                : l.composerAttachmentCount(attachments.length),
          );
        }
        if (keys == null) {
          text = imageMessage(caption, paths.map(shellPath).toList());
        }
      }
      final sig = _submissionSignature(text, keys);
      final prevRetry = _retryRequestIds[session];
      final requestId = (prevRetry != null && prevRetry.signature == sig)
          ? prevRetry.requestId
          : 'chat-${DateTime.now().microsecondsSinceEpoch}-${_reqSeq++}';
      final outcome = await _send(
        text,
        keys: keys,
        requestId: requestId,
        enter: true,
        epoch: epoch,
      );
      if (outcome == SendOutcome.unknown) {
        _retryRequestIds[session] = (signature: sig, requestId: requestId);
      } else {
        _retryRequestIds.remove(session);
      }
      accepted = outcome == SendOutcome.accepted;
      if (accepted) {
        echo?.sent = true;
      }
    } catch (error) {
      if (_isCurrent(epoch)) _flash(friendlyError(error, l));
    } finally {
      _settleSubmission(session, accepted, echo);
    }
  }

  void _settleSubmission(
    (String?, String?) session,
    bool accepted,
    LocalEcho? echo,
  ) {
    final sent = _submissions.remove(session)!;
    if (!mounted) {
      if (!accepted) {
        widget.model.sessionDrafts.mergeFailedSubmission(
          hostKey: _draftHostKey,
          terminalId: tab.terminalId,
          text: sent.caption,
          attachments: sent.attachments,
        );
      }
      return;
    }
    final active = session == _session;
    final before = active ? _tail() : null;
    if (!accepted) {
      // 失败时把发送内容还给原会话；它可能已经有一份新草稿。
      final draft = active
          ? (caption: _input.text, attachments: _attachments)
          : _inputDrafts[session];
      final restored = (
        caption: [
          sent.caption,
          draft?.caption ?? '',
        ].where((text) => text.isNotEmpty).join('\n'),
        attachments: {...sent.attachments, ...?draft?.attachments}.toList(),
      );
      if (active) {
        if (echo != null) _echoes.remove(echo);
        _setInputProgrammatically(() {
          _input.text = restored.caption;
        });
        _attachments
          ..clear()
          ..addAll(restored.attachments);
        _persistDraft();
      } else {
        _inputDrafts[session] = restored;
      }
    }
    if (before != null) {
      if (accepted) {
        _attachments.removeWhere(sent.attachments.contains);
        for (final item in sent.attachments) {
          if (item.bytes != null) _uploaded.remove(item.bytes);
          _localFiles.remove(item);
        }
        _persistDraft();
      }
      _sending = false;
      _upload = null;
      _anchor(before);
      setState(() {});
    }
  }

  Future<void> _decide(String key) async {
    final epoch = _sessionEpoch;
    _clearCompletedDocksOnSend();
    setState(() => _sending = true);
    final id = _perm.requestId;
    final behavior = permissionBehavior(key);
    var decided = false;
    if (id != null && behavior != null) {
      final current = _rpc;
      if (current != null) {
        try {
          await current.call('agent.permission.decide', {
            'requestId': id,
            'behavior': behavior,
          });
          decided = true;
          if (_isCurrent(epoch)) {
            final before = _tail();
            _perm = _perm.settle();
            _anchor(before);
            setState(() {});
          }
        } catch (_) {
          decided = false;
        }
      }
    }
    if (!decided) {
      final ptyKey = switch (key) {
        'allow' => '1',
        'allow_round' || 'allow_session' => '2',
        'deny' => '3',
        _ => key,
      };
      await _send(ptyKey, enter: false, epoch: epoch);
    }
    if (_isCurrent(epoch)) setState(() => _sending = false);
  }

  Approval? _visibleApproval() {
    if (_perm.settled) return null;
    final parsed = parseInteractivePrompt(tab.prompt)?.approval;
    if (_perm.requestId == null) return parsed;
    final tool = _perm.tool.isNotEmpty
        ? _perm.tool
        : (parsed?.tool ?? context.l10n.chatThisAction);
    final summary = parsed != null && parsed.summary.isNotEmpty
        ? parsed.summary
        : permissionSummary(_perm.input);
    return Approval(tool, summary);
  }

  Future<void> _answer(List<String> lines) async {
    final epoch = _sessionEpoch;
    _clearCompletedDocksOnSend();
    setState(() => _sending = true);
    await runAnswerSteps(
      lines: lines,
      writeBody: (line) async {
        await _send(line, enter: false, epoch: epoch);
      },
      writeEnter: () async {
        await _send('', enter: true, epoch: epoch);
      },
    );
    if (_isCurrent(epoch)) setState(() => _sending = false);
  }

  @override
  Widget build(BuildContext context) {
    final prompt = parseInteractivePrompt(tab.prompt);
    final approval = _visibleApproval();
    final canvas = Theme.of(context).scaffoldBackgroundColor;
    final settings = widget.model.settings;
    final (entries, entryKeys) = _foldedTranscript(settings.showReasoning);
    final c = PosseColors.of(context);
    final echoes = _echoes.items;
    final working = _showWorkingRow;
    final visibleTasks = filterVisibleChatTasks(_tasks.items);
    final showTasks =
        (_tasks.runningCount > 0 || visibleTasks.isNotEmpty) &&
        (_tasks.runningCount > 0 ||
            chatTasksSignature(0, visibleTasks) != _tasksDismissedSig);
    final showTodos =
        _todos.isNotEmpty && chatTodosSignature(_todos) != _todosDismissedSig;
    final queueEntries = _buildQueueTrayEntries();
    // 倒序列表底部一加行，所有下标都挪一格。按身份认行，展开着的工具组这类状态才不会错配到别的行上
    final draft = _draft;
    final rowKeys = <String>[
      if (working) 'working',
      if (draft != null) 'draft',
      for (var i = echoes.length - 1; i >= 0; i--)
        'echo:${identityHashCode(echoes[i])}',
      for (var i = entries.length - 1; i >= 0; i--) entryKeys[i],
      if (_window.hasMore) 'earlier',
    ];
    final rowIndex = {for (var i = 0; i < rowKeys.length; i++) rowKeys[i]: i};
    return Scaffold(
      backgroundColor: canvas,
      appBar: AppBar(
        titleSpacing: 0,
        // 对话页统一收口到底栏上下文表盘，避免顶栏重复展示与双 15s 轮询。
        title: SessionTitle(
          tab: tab,
          model: widget.model,
          ended: _ended,
          showContext: false,
        ),
        actions: [
          FilesButton(
            model: widget.model,
            worktree: tab.worktreeId,
            title: worktreePath(widget.model, tab.worktreeId),
          ),
          // 切到终端放进"更多"里，和终端页对称
          IconButton(
            tooltip: context.l10n.commonMore,
            icon: const ReiconView(Reicons.more),
            onPressed: () async {
              final nav = Navigator.of(context);
              final openedRpc = widget.model.rpc;
              final action = await showSessionMore(
                context,
                tab: tab,
                switchLabel:
                    widget.onOpenTerminal == null || _ended || tab.parked
                    ? null
                    : context.l10n.chatSwitchToTerminal,
                switchIcon: Reicons.terminal,
                media: hasMedia(tab),
                supportsPin: widget.model.supportsPin,
                supportsRename: widget.model.supportsRename,
                supportsRestart: widget.model.supportsRestart,
                ended: _ended,
                restarting: widget.model.isRestarting(tab.terminalId),
                tools: hasTools(tab),
              );
              if (action == null || !mounted) return;
              final current = _tab ?? tab;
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
              if (!identical(openedRpc, widget.model.rpc)) return;
              if (action == 'media') {
                nav.push(
                  MaterialPageRoute<void>(
                    builder: (_) =>
                        MediaScreen(model: widget.model, tab: current),
                  ),
                );
                return;
              }
              if (action == 'tools') {
                nav.push(
                  MaterialPageRoute<void>(
                    builder: (_) =>
                        ToolsScreen(model: widget.model, tab: current),
                  ),
                );
                return;
              }
              if (action == 'switch') {
                widget.onOpenTerminal?.call(current);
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
          ),
          const SizedBox(width: 4),
        ],
        bottom: PreferredSize(
          preferredSize: const Size.fromHeight(1),
          child: Divider(height: 1, color: c.line),
        ),
      ),
      body: SideSafe(
        child: LayoutBuilder(
          builder: (context, bodyBox) {
            final safeBottom = MediaQuery.paddingOf(context).bottom;
            final topReserve =
                (_window.pending && _window.messages.isEmpty ? 4.0 : 0.0) +
                (_window.error != null ? 52.0 : 0.0);
            final composerReserve = _ended
                ? (68.0 + safeBottom)
                : (96.0 +
                      (_attachments.isNotEmpty ? 76.0 : 0.0) +
                      (_input.text.contains('\n') || _input.text.length > 40
                          ? 96.0
                          : 0.0) +
                      (_voice.hasFailedRetry ? 48.0 : 0.0) +
                      safeBottom);
            final dockMaxHeight = math.max(
              0.0,
              math.min(
                bodyBox.maxHeight * 0.52,
                bodyBox.maxHeight - topReserve - composerReserve - 48.0,
              ),
            );
            return Column(
              children: [
            if (!tab.eligible)
              Expanded(
                child: Center(child: Text(context.l10n.chatNoTranscript)),
              )
            else ...[
              if (_window.pending && _window.messages.isEmpty)
                const LinearProgressIndicator(minHeight: 2),
              if (_window.error case final error?)
                NoticeBar(switch (error) {
                  chatReadFailed => context.l10n.chatReadFailed,
                  _ => error,
                }),
              Expanded(
                child: Stack(
                  children: [
                    Positioned.fill(
                      child: NotificationListener<ScrollStartNotification>(
                        onNotification: (n) {
                          if (n.dragDetails != null) _stick = false;
                          return false;
                        },
                        child: Builder(
                          // 取 SideSafe 之后的 context，避免把已消费的 top/left/right 安全区重新注回滚动条
                          builder: (innerContext) => MediaQuery.removePadding(
                            context: innerContext,
                            removeBottom: true,
                            child: SelectionArea(
                              child: ListViewObserver(
                                controller: _observer,
                                child: ListView.builder(
                                  controller: _scroll,
                                  reverse: true,
                                  keyboardDismissBehavior:
                                      ScrollViewKeyboardDismissBehavior.onDrag,
                                  physics: _listPhysics(context),
                                  padding: const EdgeInsets.fromLTRB(
                                    0,
                                    8,
                                    0,
                                    24,
                                  ),
                                  // 下标 0 是视觉底部。还有更早的消息时，列表最上面多一行。
                                  // 行按身份认（rowKeys）：展开着的工具组不会在别的行插进来时收起
                                  itemCount: rowKeys.length,
                                  findChildIndexCallback: (key) =>
                                      key is ValueKey<String>
                                      ? rowIndex[key.value]
                                      : null,
                                  itemBuilder: (context, index) => KeyedSubtree(
                                    key: ValueKey(rowKeys[index]),
                                    child: _row(
                                      c,
                                      index,
                                      working: working,
                                      hasDraft: draft != null,
                                      echoes: echoes,
                                      entries: entries,
                                      settings: settings,
                                    ),
                                  ),
                                ),
                              ),
                            ),
                          ),
                        ),
                      ),
                    ),
                    // 提示、上传进度、「新消息」都浮在列表底部，不挤动列表
                    if (_notice != null ||
                        (_upload ?? _attach) != null ||
                        _newBelow)
                      Positioned(
                        left: 0,
                        right: 0,
                        bottom: 12,
                        child: Column(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            if (_notice != null)
                              NoticeBar(
                                _notice!,
                                floating: true,
                                onClose: () => _flash(null),
                              ),
                            if (_notice != null &&
                                ((_upload ?? _attach) != null || _newBelow))
                              const SizedBox(height: 8),
                            // 正在发送时显示发送的进度，附加的接着在后台传
                            if (_upload ?? _attach case (
                              final i,
                              final n,
                              final done,
                            ))
                              UploadBar(
                                index: i,
                                count: n,
                                done: done,
                                files: _upload == null,
                              )
                            else if (_newBelow)
                              Center(child: _newBelowButton(c)),
                          ],
                        ),
                      ),
                  ],
                ),
              ),
            ],
            ChatDockContainer(
              maxHeight: dockMaxHeight,
              children: [
                if (showTodos)
                  ChatTodoBar(
                    items: _todos,
                    collapsed: _todosCollapsed,
                    working: _working,
                    onToggle: () =>
                        setState(() => _todosCollapsed = !_todosCollapsed),
                    onDismiss: _todos.every((t) => t.status == 'completed')
                        ? () {
                            _todosAutoHideTimer?.cancel();
                            setState(
                              () => _todosDismissedSig = chatTodosSignature(
                                _todos,
                              ),
                            );
                          }
                        : null,
                  ),
                if (showTasks)
                  ChatTasksBar(
                    runningCount: _tasks.runningCount,
                    items: visibleTasks,
                    collapsed: _tasksCollapsed,
                    onToggle: () => setState(() {
                      _tasksCollapsed = !_tasksCollapsed;
                      _tasksUserToggled = true;
                    }),
                    onTapTask: (item) {
                      final epoch = _sessionEpoch;
                      unawaited(
                        openChatTaskItem(
                          context,
                          widget.model,
                          item,
                          fallbackWorktreeId: tab.worktreeId,
                          onNotice: _flash,
                          isCurrent: () => _isCurrent(epoch),
                        ),
                      );
                    },
                    onDismiss: _tasks.runningCount == 0
                        ? () => setState(
                            () => _tasksDismissedSig = chatTasksSignature(
                              0,
                              visibleTasks,
                            ),
                          )
                        : null,
                    onOpenTerminal:
                        widget.onOpenTerminal == null || _ended || tab.parked
                        ? null
                        : () => widget.onOpenTerminal!(tab),
                  ),
                if (approval != null)
                  ApprovalCard(
                    approval: approval,
                    permId: _perm.requestId ?? '',
                    fullCommand: _perm.fullCommand.isNotEmpty
                        ? _perm.fullCommand
                        : permissionFullCommand(_perm.input),
                    workspace: _perm.workspace,
                    blockedSegments: _perm.blockedSegments,
                    ruleLabel: _perm.ruleLabel,
                    allowRoundEligible: _perm.allowRoundEligible,
                    busy: _sending,
                    onDecision: _decide,
                    onPeekTerminal:
                        widget.onOpenTerminal == null || _ended || tab.parked
                        ? null
                        : () => widget.onOpenTerminal!(tab),
                  )
                else if (prompt != null &&
                    prompt.questions.isNotEmpty &&
                    !_sending)
                  QuestionCard(questions: prompt.questions, onSubmit: _answer),
                if (queueEntries.isNotEmpty || _queue.paused)
                  ChatQueueTray(
                    entries: queueEntries,
                    paused: _queue.paused,
                    collapsed: _queueCollapsed,
                    waitingApproval: approval != null,
                    pauseErrorText: _queue.pauseErrorText.isNotEmpty
                        ? _queue.pauseErrorText
                        : _queue.pauseError,
                    resumeBusy: _queueResuming,
                    onToggle: () =>
                        setState(() => _queueCollapsed = !_queueCollapsed),
                    onResume: _queue.paused
                        ? () => unawaited(_queueResume())
                        : null,
                    onSendNow: (entry) {
                      final item = _queue.items
                          .where((i) => i.id == entry.id)
                          .firstOrNull;
                      if (item != null) unawaited(_queueSendNow(item));
                    },
                    onRecall: (entry) {
                      final item = _queue.items
                          .where((i) => i.id == entry.id)
                          .firstOrNull;
                      if (item != null) unawaited(_queueRecall(item));
                    },
                    onRemove: (entry) {
                      final item = _queue.items
                          .where((i) => i.id == entry.id)
                          .firstOrNull;
                      if (item != null) unawaited(_queueRemove(item));
                    },
                    onTapThumb: (entry, idx) {
                      final item = _queue.items
                          .where((i) => i.id == entry.id)
                          .firstOrNull;
                      if (item != null) {
                        unawaited(_openQueueThumbLightbox(item, idx));
                      }
                    },
                  ),
              ],
            ),
            if (tab.eligible || _ended)
              ChatComposer(
                controller: _input,
                focusNode: _focus,
                attachments: _attachments,
                sending: _sending,
                connected: _rpc != null,
                ended: _ended,
                working: _working,
                stopping: _stopping,
                onStop: () => unawaited(_softStop()),
                contextControl: _contextApplicable && !_ended
                    ? ContextGaugeButton(
                        percent: _contextBreakdown?.known == true
                            ? _contextBreakdown!.percent
                            : null,
                        usedTokens: _contextBreakdown?.known == true
                            ? _contextBreakdown!.totalTokens
                            : 0,
                        onTap: () => unawaited(_openContextSheet()),
                      )
                    : null,
                hint: context.l10n.chatReplyHint(
                  chatWho(context.l10n, 'assistant', tab.agent),
                ),
                onChanged: (_) => setState(() {}),
                onSubmit: _submit,
                onPickImage: _pickImage,
                onPickSnippet: () => unawaited(_openSnippets()),
                onRemoveAttachment: (index) {
                  setState(() {
                    _retryRequestIds.remove(_session);
                    final removed = _attachments.removeAt(index);
                    if (removed.bytes != null) _uploaded.remove(removed.bytes);
                    _localFiles.remove(removed);
                  });
                  _persistDraft();
                },
                onTapAttachment: (index) => unawaited(_onTapAttachment(index)),
                onPaste: () => unawaited(_pasteClipboard()),
                onContentInserted: _onContentInserted,
                voice: _voice,
              ),
              ],
            );
          },
        ),
      ),
    );
  }

  Widget _row(
    PosseColors c,
    int index, {
    required bool working,
    required bool hasDraft,
    required List<LocalEcho> echoes,
    required List<TranscriptEntry> entries,
    required AppSettings settings,
  }) {
    var at = index;
    if (working) {
      if (at == 0) {
        return ValueListenableBuilder<String?>(
          valueListenable: _statusText,
          builder: (_, status, _) =>
              WorkingRow(status: status, tool: tab.toolName),
        );
      }
      at--;
    }
    if (hasDraft) {
      if (at == 0) {
        return ValueListenableBuilder<String?>(
          valueListenable: _draftText,
          builder: (_, text, _) => text == null
              ? const SizedBox.shrink()
              : DraftBubble(text: text, agent: tab.agent),
        );
      }
      at--;
    }
    if (at < echoes.length) {
      return EchoBubble(echo: echoes[echoes.length - 1 - at]);
    }
    at -= echoes.length;
    if (at < entries.length) {
      final entry = entries[entries.length - 1 - at];
      if (entry.tools) {
        return ToolRun(
          blocks: entry.blocks,
          initiallyOpen: settings.expandTools,
        );
      }
      final epoch = _sessionEpoch;
      return MessageBubble(
        message: entry.message!,
        blocks: entry.blocks,
        agent: tab.agent,
        imageCache: _imageCache,
        // 已结束或休眠终端不再传旧 terminalId，避免点击大图走 liveSession 报 not_found。
        terminalId: (_ended || tab.parked) ? null : tab.terminalId,
        sessionId: tab.sessionId,
        onTapTaskId: (id) => unawaited(
          openTaskById(
            context,
            widget.model,
            id,
            fallbackWorktreeId: tab.worktreeId,
            onNotice: _flash,
            isCurrent: () => _isCurrent(epoch),
          ),
        ),
      );
    }
    return EarlierRow(
      loading: _loadingEarlier,
      failed: _earlierFailed,
      onLoad: () => unawaited(_loadEarlier(manual: true)),
    );
  }

  ScrollPhysics _listPhysics(BuildContext context) {
    final platform = Theme.of(context).platform;
    if (platform == TargetPlatform.iOS || platform == TargetPlatform.macOS) {
      return ChatObserverBouncingScrollPhysics(
        observer: _chatObserver,
        parent: const AlwaysScrollableScrollPhysics(),
      );
    }
    return ChatObserverClampingScrollPhysics(
      observer: _chatObserver,
      parent: const AlwaysScrollableScrollPhysics(),
    );
  }

  List<ChatQueueTrayEntry> _buildQueueTrayEntries() {
    if (_queue.items.isEmpty) return const [];
    final l = context.l10n;
    final terminalId = tab.terminalId;
    final agent = tab.agent;
    final sessionId = tab.sessionId;
    return [
      for (final item in _queue.items)
        _chatQueueTrayEntry(
          item,
          l: l,
          busy: _queueBusyIds.contains(item.id),
          loadThumb: (handle) async {
            final img = await _imageCache.load(
              handle: handle,
              terminal: (_ended || tab.parked) ? null : terminalId,
              agent: agent,
              sessionId: sessionId,
              maxPx: 256,
            );
            return img?.bytes;
          },
          loadFull: (handle) async {
            final img = await _imageCache.load(
              handle: handle,
              terminal: (_ended || tab.parked) ? null : terminalId,
              agent: agent,
              sessionId: sessionId,
              maxPx: 2048,
            );
            return img?.bytes;
          },
        ),
    ];
  }

  ChatQueueTrayEntry _chatQueueTrayEntry(
    ChatQueueItem item, {
    required AppLocalizations l,
    required bool busy,
    required Future<Uint8List?> Function(String handle) loadThumb,
    required Future<Uint8List?> Function(String handle) loadFull,
  }) {
    final rawText = item.caption.isNotEmpty ? item.caption : item.rawText;
    final text = rawText.trim().replaceAll(RegExp(r'\s+'), ' ');
    final imageAtts = [
      for (final a in item.attachments)
        if (a.isImage && a.effectiveHandle.isNotEmpty) a,
    ];
    final nonImageNames = [
      for (final a in item.attachments)
        if (!a.isImage && a.name.isNotEmpty) a.name,
    ];
    var summary = text;
    var muted = false;
    if (summary.isEmpty) {
      if (nonImageNames.isNotEmpty) {
        summary = nonImageNames.join(', ');
      } else if (imageAtts.isNotEmpty) {
        summary = l.chatImageCount(imageAtts.length);
      } else if (item.attachments.isNotEmpty) {
        summary = l.composerAttachmentCount(item.attachments.length);
      }
      muted = true;
    } else if (nonImageNames.isNotEmpty) {
      summary = '$summary · ${nonImageNames.join(', ')}';
    }
    return ChatQueueTrayEntry(
      id: item.id,
      summary: summary,
      summaryMuted: muted,
      thumbs: [
        for (final a in imageAtts)
          ChatQueueTrayThumb(
            label: a.name,
            thumbKey: '${item.id}:${a.effectiveHandle}',
            loadThumb: () =>
                loadThumb(a.imageRef.isNotEmpty ? a.imageRef : a.effectiveHandle),
            loadFull: () =>
                loadFull(a.imageRef.isNotEmpty ? a.imageRef : a.effectiveHandle),
          ),
      ],
      busy: busy,
    );
  }

  /// agent 在干活时对话最后一行转着星号，看得出它还在；停下、断线或会话结束就不画。
  bool get _working {
    return !_ended &&
        _rpc != null &&
        (agentStateOf(tab.state) == AgentState.working ||
            (_status?.isNotEmpty ?? false));
  }

  /// 行内「正在处理」条在挂起权限审批卡时自动隐藏，避免与审批卡冲突。
  bool get _showWorkingRow => _working && _visibleApproval() == null;

  /// 草稿变了：断线、撤掉都传 null。
  void _setDraft(String? next) {
    if (!mounted || next == _draft) return;
    final hadDraft = _draft != null;
    final hasDraft = next != null;
    final atBottom =
        !_scroll.hasClients ||
        _scroll.position.pixels <= _chatObserver.fixedPositionOffset;
    if (hadDraft && hasDraft && atBottom) {
      // 贴底流式追加仅局部刷新 DraftBubble，避免每帧重建整个 SelectionArea 与历史消息列表。
      _draft = next;
      _draftText.value = next;
      if (_stick) _jumpToLatest();
      return;
    }
    final before = _tail();
    _draft = next;
    _draftText.value = next;
    _anchor(before);
    setState(() {});
  }

  /// 倒序列表的下标顺序：下标 0 是视觉底部。不含「更早的消息」那一行，它只加在尾部。
  ChatTail _tail() {
    final settings = widget.model.settings;
    final (entries, ids) = _foldedTranscript(settings.showReasoning);
    final echoes = _echoes.items;
    final keys = <String>[];
    final sizes = <int>[];
    if (_showWorkingRow) {
      keys.add('working');
      sizes.add(_status?.length ?? 0);
    }
    if (_draft case final draft?) {
      keys.add('draft');
      sizes.add(draft.length);
    }
    for (var i = echoes.length - 1; i >= 0; i--) {
      final echo = echoes[i];
      keys.add('echo:${identityHashCode(echo)}');
      sizes.add(echo.text.length + echo.images);
    }
    for (var i = entries.length - 1; i >= 0; i--) {
      keys.add(ids[i]);
      sizes.add(entrySize(entries[i]));
    }
    return ChatTail(keys, sizes);
  }

  /// 插入、删除或变高之前记下参照行，布局后按它修正偏移。纯往顶部追加历史时不修正。
  void _anchor(ChatTail before) {
    if (!_scroll.hasClients) return;
    if (_stick) {
      _jumpToLatest();
      return;
    }
    final first = _observer.observeFirstItem()?.index ?? 0;
    final plan = anchorPlan(before, _tail(), from: first);
    if (plan == null) return;
    if (_scroll.position.pixels > _chatObserver.fixedPositionOffset) {
      _newBelow = true;
    }
    _chatObserver.standby(
      mode: ChatScrollObserverHandleMode.specified,
      refIndexType: ChatScrollObserverRefIndexType.itemIndex,
      refItemIndex: plan.before,
      refItemIndexAfterUpdate: plan.after,
    );
  }

  Widget _newBelowButton(PosseColors c) {
    return TextButton(
      style: TextButton.styleFrom(
        minimumSize: const Size(0, 32),
        padding: const EdgeInsets.symmetric(horizontal: 12),
        backgroundColor: c.card,
        foregroundColor: c.accent,
        textStyle: const TextStyle(
          fontFamily: uiFontFamily,
          fontFamilyFallback: uiFontFallback,
          fontSize: Fs.small,
          fontWeight: Fw.medium,
        ),
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(Rd.pill),
          side: BorderSide(color: c.line),
        ),
      ),
      onPressed: () {
        if (_scroll.hasClients) _scroll.jumpTo(0);
        setState(() => _newBelow = false);
      },
      child: Text(context.l10n.chatNewMessages),
    );
  }
}
