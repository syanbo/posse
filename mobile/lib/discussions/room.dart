import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';

import 'package:file_selector/file_selector.dart';
import 'package:crypto/crypto.dart';
import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:scrollview_observer/scrollview_observer.dart';
import 'package:url_launcher/url_launcher.dart';

import '../app_state.dart';
import '../chat/anchor.dart';
import '../chat/bubbles.dart';
import '../chat/chat_image.dart';
import '../chat/composer_attachments.dart';
import '../chat/dock_widgets.dart';
import '../chat/image_pick.dart';
import '../chat/markdown_view.dart';
import '../chat/models.dart';
import '../chat/task_jump.dart';
import '../files/save.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../workspace/models.dart';
import '../workspace/workspace.dart';
import 'api.dart';
import 'forms.dart';
import 'member_form.dart';
import 'models.dart';
import 'profile.dart';
import 'turns.dart';
import '../voice/voice_bar.dart';
import '../voice/voice_config.dart';
import '../voice/voice_controller.dart';
import '../snippets/snippets_sheet.dart';
import '../ui/reicon.dart';

part 'room_composer.dart';
part 'room_details.dart';
part 'room_message.dart';

class DiscussionRoom extends StatefulWidget {
  const DiscussionRoom({
    super.key,
    required this.api,
    required this.room,
    required this.self,
  });
  final DiscussionApi api;
  final String room, self;
  @override
  State<DiscussionRoom> createState() => _DiscussionRoomState();
}

class _DiscussionRoomState extends State<DiscussionRoom>
    with WidgetsBindingObserver {
  late final state = DiscussionState(widget.api.call, widget.room);
  late final thumbs = DiscThumbs(widget.api);
  late final storage = DiscussionStorage(
    widget.api.computer ?? '',
    widget.room,
  );
  final input = TextEditingController();
  late final VoiceController voice;
  /// 讨论锁定态（pending != null）下收到的转写结果暂存于此，解锁后自动合并回输入框不丢话。
  String deferredVoiceDraft = '';
  final scroll = ScrollController();
  late final observer = ListObserverController(controller: scroll)
    ..cacheJumpIndexOffset = false;
  late final ChatScrollObserver chatObserver = ChatScrollObserver(observer)
    ..fixedPositionOffset = 48
    ..toRebuildScrollViewCallback = () {
      if (mounted) setState(() {});
    };
  ChatTail _lastTail = const ChatTail([], []);
  Timer? timer, saveTimer, clockTimer;
  bool foreground = true,
      sending = false,
      pickingAttachment = false,
      attaching = false,
      uploading = false,
      restored = false;
  double progress = 0;
  int uploadIndex = 0, uploadCount = 0;
  String quote = '', clientId = '';

  /// 已展开过程面板的执行 ID、缓存的摘要、加载态与报错（仅留内存，不落盘）。
  final expandedTrace = <String>{};
  final traceCache = <String, DiscJson>{};
  final traceLoading = <String>{};
  final traceError = <String, Object>{};

  /// 正在回答的问题（question ID）和提问的 Agent 名字：输入框此时发的是回答。
  String answering = '', answerTo = '';

  /// 多选问题的未提交勾选下标与可选附言（按任务问题 ID 索引，随消息保留在内存）。
  final multiSelected = <String, Set<int>>{};
  final multiNotes = <String, String>{};
  final focus = FocusNode();
  final searchInput = TextEditingController();
  bool searching = false, searchBusy = false;
  int searchGen = 0;

  /// 搜索结果；null 是还没搜。
  List<DiscJson>? hits;
  int read = 0;
  List<DiscJson> attachments = [];
  /// 从讨论预发送队列召回的附件（24h 租约免重传：每项含 token/attachmentId/name/type/size）。
  List<DiscJson> recalledAttachments = [];
  final localFiles = <String, XFile>{};
  /// 仅留内存的待发图片预览字节（按 staged 索引，不写入草稿持久化）。
  final attachmentPreviews = <String, Uint8List>{};
  DiscJson? pending;

  /// 底部停靠栈状态（Todo / 多级后台任务 / 排队消息 / 无弹窗软停）。
  bool todosCollapsed = false;
  String todosDismissedSig = '';
  String todosAutoHideArmedSig = '';
  Timer? todosAutoHideTimer;
  String _lastInputText = '';
  bool tasksCollapsed = false;
  bool tasksUserToggled = false;
  bool tasksHadRunning = false;
  String tasksDismissedSig = '';
  bool queueCollapsed = false;
  final queueBusyIds = <String>{};
  bool queueResuming = false;
  bool discQueueUnsupported = false;
  bool stopping = false;
  final expandedCardRaw = <String>{};

  /// 操作的报错。放在 notifier 里：详情页是压在上面的另一个页面，房间页 setState 不会重画它，
  /// 它要自己听着，报错才看得见
  final errorNote = ValueNotifier<Object?>(null);
  Object? get error => errorNote.value;
  set error(Object? value) => errorNote.value = value;

  /// 详情页开着：房间页不是最上面的页面，轮询照常（加入申请、成员要跟着变）
  var detailsOpen = false;
  var resetting = false;

  /// 新版无框回合流与 4-Tab 详情抽屉本地状态
  String turnFilter = ''; // ''=全部 | 'attention'=待处理 | 'starred'=关键
  final expandedChatter = <String>{};
  final expandedDrafts = <String>{};
  bool showSilentTurns = false;
  final expandedCardPanels = <String>{};
  bool syncToLark = false;
  String botMemory = '';
  String botSoul = '';
  bool memoryLoaded = false;
  bool memoryLoading = false;
  bool memorySaving = false;
  String memoryError = '';
  String memoryNotice = '';
  final memoryQuickInput = TextEditingController();
  final memoryNotifier = ValueNotifier<int>(0);

  /// 这台电脑的名字和头像（profile.get）；旧电脑没有这个接口时为空。
  DiscJson ownProfile = {};
  bool get writable =>
      state.discussion.isNotEmpty &&
      widget.api.connected &&
      state.discussion['status'] != 'archived';
  /// 列表采用倒序（reverse: true），pixels == 0 即视觉最底部。
  bool get atBottom => !scroll.hasClients || scroll.position.pixels < 48;
  bool wasAtBottom = true;
  int _scrollGen = 0;
  bool _pointerDown = false;
  bool _userDragging = false;
  bool _sawUserScroll = false;
  double _lastScrollPixels = 0;
  bool _earlierFailed = false;
  DateTime? _earlierRetryAt;
  bool _newerFailed = false;
  DateTime? _newerRetryAt;
  var _autoBackfillPages = 0;

  bool get _userActive => _pointerDown || _userDragging;
  bool get _userScrolling => _userDragging || _sawUserScroll;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    state.addListener(changed);
    scroll.addListener(scrolled);
    input.addListener(_onInputChanged);
    voice = VoiceController(
      readConfig: () => VoiceConfig.fromSettings(widget.api.model.settings),
      readContextTerms: () => [
        if (discText(state.discussion, 'title').isNotEmpty)
          discText(state.discussion, 'title'),
        for (final m in activeMembers)
          if (discText(m, 'name').isNotEmpty) discText(m, 'name'),
      ],
      onResult: (text) {
        if (!mounted) return;
        if (pending != null) {
          final merged = mergeVoiceDraft(
            current: deferredVoiceDraft,
            start: deferredVoiceDraft.length,
            end: deferredVoiceDraft.length,
            incoming: text,
          );
          deferredVoiceDraft = merged.text;
          return;
        }
        _applyVoiceDraftText(text);
      },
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
            showVoiceConfigPrompt(
              context,
              model: widget.api.model,
              code: code,
            ),
          );
          return;
        }
        setState(() => error = voiceErrorMessage(context.l10n, code));
      },
    );
    unawaited(start());
    unawaited(loadProfile());
    timer = Timer.periodic(const Duration(seconds: 2), (_) {
      if (foreground &&
          (ModalRoute.of(context)?.isCurrent == true || detailsOpen)) {
        unawaited(poll());
      }
    });
  }

  void _applyVoiceDraftText(String text) {
    final sel = input.selection;
    final merged = mergeVoiceDraft(
      current: input.text,
      start: sel.isValid ? sel.start : input.text.length,
      end: sel.isValid ? sel.end : input.text.length,
      incoming: text,
    );
    input.value = TextEditingValue(
      text: merged.text,
      selection: TextSelection.collapsed(offset: merged.cursor),
    );
    scheduleSave();
    update(() {});
  }

  void flushDeferredVoiceDraft() {
    if (pending != null || deferredVoiceDraft.isEmpty) return;
    final text = deferredVoiceDraft;
    deferredVoiceDraft = '';
    _applyVoiceDraftText(text);
  }

  void _onInputChanged() {
    final text = input.text;
    if (text == _lastInputText) return;
    _lastInputText = text;
    if (restored && pending == null && clientId.isNotEmpty) {
      // 非 pending 锁定态下修改草稿正文立即失效旧 clientId，避免被服务端幂等去重吞掉新稿。
      clientId = '';
    }
    scheduleSave();
  }

  Future<void> start() async {
    final saved = await storage.read();
    if (!mounted) return;
    setState(() {
      final savedBody = discText(saved, 'body');
      _lastInputText = savedBody;
      input.text = savedBody;
      quote = discText(saved, 'quote');
      answering = discText(saved, 'answering');
      answerTo = discText(saved, 'answerTo');
      clientId = discText(saved, 'clientId');
      read = discInt(saved, 'read');
      attachments = discList(saved['attachments']);
      recalledAttachments = discList(saved['recalledAttachments']);
      if (saved['pending'] is Map) pending = discMap(saved['pending']);
      restored = true;
    });
    await state.page();
    markReadIfLatest();
    await bottom();
    _backfillEarlierIfUnderfilled();
  }

  /// 首屏折叠大量飞书静默/旁听消息导致内容未撑满视口（maxScrollExtent == 0 无法滑动）时，
  /// 对齐会话页自动补拉更早页，单次封顶 2 页，既能立刻进入可滑动预加载态又避免全静默群无上限拉页。
  void _backfillEarlierIfUnderfilled() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted ||
          !scroll.hasClients ||
          state.loading ||
          !state.more ||
          _autoBackfillPages >= 2) {
        return;
      }
      if (_earlierRetryAt != null &&
          DateTime.now().isBefore(_earlierRetryAt!)) {
        return;
      }
      if (scroll.position.maxScrollExtent <= 0.5) {
        _autoBackfillPages++;
        unawaited(earlier());
      }
    });
  }

  Future<void> loadProfile() async {
    try {
      final r = await widget.api.call('profile.get', {});
      if (mounted) setState(() => ownProfile = r);
    } catch (_) {
      // 旧电脑：头像画首字，没有资料入口
    }
  }

  int _feedItemSize(DiscFeedItem it) {
    var size = 0;
    if (it.msg case final m?) {
      size += discText(m, 'body').length;
      size += discList(m['attachments']).length * 100;
      if (m['hasReport'] == true) size += 80;
    }
    for (final x in it.execs) {
      final id = discText(x, 'id');
      size += discText(x, 'state').length + discText(x, 'reason').length + 32;
      final prog = discMap(state.progress[id]);
      if (prog.isNotEmpty) {
        size += discText(prog, 'draft').length + discText(prog, 'detail').length;
      }
      final st = discText(x, 'state');
      final wid = discText(x, 'worker');
      if ((st == 'starting' || st == 'running') &&
          (prog['waiting'] == true || discText(state.live, wid) == 'waiting')) {
        size += 96 + discText(prog, 'waitingMessage').length;
      }
      if (expandedTrace.contains(id)) {
        size += discInt(traceCache[id] ?? const {}, 'eventCount') * 16 + 64;
      }
    }
    for (final p in state.permissions) {
      final eid = discText(p, 'execId');
      if (it.execs.any((x) => discText(x, 'id') == eid)) {
        size += discText(p, 'summary').length + 120;
      }
    }
    size += it.msgIds.length * 8 + it.supersededDrafts.length * 16;
    return size;
  }

  /// 生成与倒序列表一致的尾快照（下标 0 为视觉最底部），供 [anchorPlan] 判定视口补偿。
  ChatTail _feedTail([List<DiscFeedItem>? items]) {
    final list = items ?? currentFeed().items;
    final keys = <String>[];
    final sizes = <int>[];
    for (var i = list.length - 1; i >= 0; i--) {
      final it = list[i];
      keys.add(it.key);
      sizes.add(_feedItemSize(it));
    }
    return ChatTail(keys, sizes);
  }

  ScrollPhysics _listPhysics(BuildContext context) {
    final platform = Theme.of(context).platform;
    if (platform == TargetPlatform.iOS || platform == TargetPlatform.macOS) {
      return ChatObserverBouncingScrollPhysics(
        observer: chatObserver,
        parent: const AlwaysScrollableScrollPhysics(),
      );
    }
    return ChatObserverClampingScrollPhysics(
      observer: chatObserver,
      parent: const AlwaysScrollableScrollPhysics(),
    );
  }

  void changed() {
    pruneAnsweredMultiDrafts();
    syncClock();
    syncDockStates();
    final nextTail = _feedTail();
    final beforeTail = _lastTail;
    _lastTail = nextTail;
    if (!mounted) return;
    // 上滑阅读旧消息期间，底部插入新消息、增高或 500 条滑窗裁剪尾部时，通过 ChatScrollObserver
    // 锁定当前视口参照行，避免画面随新消息向下跳移。
    if (scroll.hasClients && !atBottom && beforeTail.keys.isNotEmpty) {
      final first = observer.observeFirstItem()?.index ?? 0;
      final plan = anchorPlan(beforeTail, nextTail, from: first);
      if (plan != null) {
        chatObserver.standby(
          mode: ChatScrollObserverHandleMode.specified,
          refIndexType: ChatScrollObserverRefIndexType.itemIndex,
          refItemIndex: plan.before,
          refItemIndexAfterUpdate: plan.after,
        );
      }
    }
    setState(() {});
  }

  bool isQuestionAnswered(String question) =>
      question.isNotEmpty &&
      state.messages.any(
        (m) => m['kind'] == 'answer' && discText(m, 'question') == question,
      );

  /// 收到其他端或本机回传的答案消息后，仅清理已确认回答的多选草稿。
  void pruneAnsweredMultiDrafts() {
    if (multiSelected.isEmpty && multiNotes.isEmpty) return;
    for (final m in state.messages) {
      if (m['kind'] != 'answer') continue;
      final q = discText(m, 'question');
      if (q.isEmpty) continue;
      multiSelected.remove(q);
      multiNotes.remove(q);
    }
  }

  /// 仅当存在带 startedAt 的进行中执行时开启 1 秒耗时刷新，其余时刻不挂定时器。
  void syncClock() {
    final need = state.executions.any(
      (x) =>
          const {'starting', 'running', 'waiting'}.contains(x['state']) &&
          DateTime.tryParse(discText(x, 'startedAt')) != null,
    );
    if (need) {
      clockTimer ??= Timer.periodic(const Duration(seconds: 1), (_) {
        if (mounted && foreground) setState(() {});
      });
    } else {
      clockTimer?.cancel();
      clockTimer = null;
    }
  }

  void toggleTrace(String execId) {
    if (execId.isEmpty) return;
    if (expandedTrace.contains(execId)) {
      setState(() => expandedTrace.remove(execId));
      return;
    }
    setState(() => expandedTrace.add(execId));
    unawaited(loadTrace(execId));
  }

  Future<void> loadTrace(String execId) async {
    if (execId.isEmpty || traceLoading.contains(execId)) return;
    setState(() {
      traceLoading.add(execId);
      traceError.remove(execId);
    });
    try {
      final r = await widget.api.call('execution.trace', {'execution': execId});
      if (!mounted) return;
      setState(() {
        traceCache[execId] = r;
        traceError.remove(execId);
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        if (!traceCache.containsKey(execId)) traceError[execId] = e;
      });
    } finally {
      if (mounted) setState(() => traceLoading.remove(execId));
    }
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState s) {
    foreground = s == AppLifecycleState.resumed;
    if (foreground) {
      unawaited(poll());
    } else if (restored) {
      unawaited(save());
    }
  }

  @override
  void dispose() {
    timer?.cancel();
    saveTimer?.cancel();
    clockTimer?.cancel();
    todosAutoHideTimer?.cancel();
    if (restored) unawaited(save());
    WidgetsBinding.instance.removeObserver(this);
    input.removeListener(_onInputChanged);
    input.dispose();
    voice.dispose();
    focus.dispose();
    searchInput.dispose();
    scroll.dispose();
    state.removeListener(changed);
    state.dispose();
    errorNote.dispose();
    memoryQuickInput.dispose();
    memoryNotifier.dispose();
    super.dispose();
  }

  void scheduleSave() {
    if (!restored) return;
    saveTimer?.cancel();
    saveTimer = Timer(const Duration(milliseconds: 300), () {
      unawaited(save());
    });
  }

  Future<void> save() => storage.write({
    'body': input.text,
    'quote': quote,
    'answering': answering,
    'answerTo': answerTo,
    'clientId': clientId,
    'read': read,
    'attachments': attachments,
    if (recalledAttachments.isNotEmpty)
      'recalledAttachments': recalledAttachments,
    if (pending != null) 'pending': pending,
  });
  int get _latestReadSeq => max(state.last, discInt(state.discussion, 'msgSeq'));

  /// 将已读游标推进到当前最新 msgSeq，并立刻同步内存模型与持久化存储，
  /// 避免长消息未滚到底、msgSeq > state.last 或 300ms 防抖与退出页面竞态导致未读红点消不掉。
  void markReadIfLatest({bool requireBottom = false}) {
    if (!mounted || !restored || !state.latest || state.discussion.isEmpty) {
      return;
    }
    if (!foreground || ModalRoute.of(context)?.isCurrent != true) return;
    if (requireBottom && !atBottom) return;
    final target = _latestReadSeq;
    if (target <= read) return;
    read = target;
    widget.api.model.markBotChatRead(
      widget.room,
      read,
      computerId: widget.api.computer,
    );
    saveTimer?.cancel();
    unawaited(save());
  }

  void scrolled() {
    if (mounted && wasAtBottom != atBottom) {
      setState(() => wasAtBottom = atBottom);
    }
    markReadIfLatest(requireBottom: true);
    if (!scroll.hasClients) return;
    final pos = scroll.position;
    final px = pos.pixels;
    final prev = _lastScrollPixels;
    _lastScrollPixels = px;
    if (!_userScrolling || state.loading) return;
    _autoBackfillPages = 0;
    // 倒序列表：pixels 增大为向上翻阅更早历史，pixels 减小为向下翻阅更新消息；
    // 排除 iOS 触底（px < 0）或触顶（px > maxScrollExtent）弹性越界回弹期间的反向位移动作。
    if (px > prev && px > 0 && prev >= 0 && state.more && nearEarliest(pos)) {
      unawaited(earlier());
    } else if (px < prev &&
        px < pos.maxScrollExtent &&
        prev <= pos.maxScrollExtent &&
        state.moreAfter &&
        px <= earlierThreshold) {
      unawaited(newer());
    }
  }

  Future<void> poll() async {
    if (!widget.api.connected) {
      if (mounted) setState(() {});
      return;
    }
    final follow = atBottom;
    final genBefore = _scrollGen;
    final prevRev = state.rev;
    final prevLast = state.last;
    final prevMsgLen = state.messages.length;
    final prevExecLen = state.executions.length;
    final prevPermLen = state.permissions.length;
    await state.poll();
    if (!mounted) return;
    // 已展开的过程面板：进行中或尚未固化时顺手刷新
    for (final id in expandedTrace.toList()) {
      final x = state.executions.where((e) => e['id'] == id).firstOrNull;
      if (x == null || !discMine(x, widget.self)) continue;
      final active = const {'starting', 'running', 'waiting'}.contains(
        x['state'],
      );
      if (active || traceCache[id]?['finalized'] != true) {
        unawaited(loadTrace(id));
      }
    }
    final hasActiveExec = state.executions.any(
      (x) => const {'starting', 'running', 'waiting'}.contains(x['state']),
    );
    final changed =
        state.rev != prevRev ||
        state.last != prevLast ||
        state.messages.length != prevMsgLen ||
        state.executions.length != prevExecLen ||
        state.permissions.length != prevPermLen ||
        hasActiveExec;
    if (follow && state.latest) {
      markReadIfLatest();
      if (changed && genBefore == _scrollGen && atBottom && !_userActive) {
        await bottom();
      }
    } else {
      markReadIfLatest(requireBottom: true);
    }
  }

  /// 倒序列表的底部固定在 0：首次进房首帧即定在最底，无需多帧补跳；上滑后点「跳到最新」也一次到位。
  Future<void> bottom() async {
    if (!mounted) return;
    final gen = ++_scrollGen;
    await WidgetsBinding.instance.endOfFrame;
    if (!mounted || gen != _scrollGen || _pointerDown) return;
    if (!scroll.hasClients) {
      markReadIfLatest();
      return;
    }
    if (scroll.offset > 0.5) {
      scroll.jumpTo(0);
    }
    scrolled();
  }

  void _resetPagingErrors() {
    _earlierRetryAt = null;
    _newerRetryAt = null;
    if ((_earlierFailed || _newerFailed) && mounted) {
      setState(() {
        _earlierFailed = false;
        _newerFailed = false;
      });
    } else {
      _earlierFailed = false;
      _newerFailed = false;
    }
  }

  Future<void> latest() async {
    _autoBackfillPages = 0;
    await state.page();
    if (!mounted) return;
    if (state.error == null) _resetPagingErrors();
    markReadIfLatest();
    await bottom();
    _backfillEarlierIfUnderfilled();
  }

  String get currentBotId {
    final direct = discText(state.discussion, 'botId');
    if (direct.isNotEmpty) return direct;
    final single = singleDirectBot;
    if (single == null) return '';
    return discText(single, 'botId');
  }

  bool get isLarkGroup =>
      state.discussion['lark'] == true &&
      discText(state.discussion, 'larkChatType') == 'group';

  /// 1:1 纯主人直聊判定（对齐桌面端 discIsDirect1on1）：
  /// 1. 超过 1 个活跃成员为多人讨论；
  /// 2. 绑定飞书时仅放行 p2p，且排除个人飞书分身/外部白名单单聊（成员绑 botId 但顶层 discussion.botId 为空）；
  /// 3. 扫描已加载消息：含外部飞书卡片或非托管子任务的他人发言则退回方案 A 群聊布局。
  bool get isDirectBotChat {
    if (activeMembers.length > 1) return false;
    final discBotId = discText(state.discussion, 'botId');
    final hasMemberBot = activeMembers.any(
      (m) => discText(m, 'botId').isNotEmpty,
    );
    if (state.discussion['lark'] == true) {
      if (discText(state.discussion, 'larkChatType') != 'p2p') return false;
      if (discBotId.isEmpty && hasMemberBot) return false;
    } else {
      if (!isBotManagedRoom && !hasMemberBot) return false;
    }
    for (final m in state.messages) {
      if (discMap(m['card']).isNotEmpty && isDiscLarkPeerMessage(m)) {
        return false;
      }
      if (m['kind'] != 'user') continue;
      if (discText(m, 'body').trimLeft().startsWith('[Managed subtask ')) {
        continue;
      }
      if (isDiscLarkPeerMessage(m) || !own(m)) {
        return false;
      }
    }
    return true;
  }

  /// 收集当前房间展示用的成员 Todo 列表（优先单机器人，其次首个非空成员）。
  List<ChatTodoItem> activeMemberTodos() {
    if (state.memberTodos.isEmpty) return const [];
    final single = singleDirectBot;
    if (single != null) {
      final sid = discText(single, 'id');
      final list = state.memberTodos[sid];
      if (list != null && list.isNotEmpty) return list;
    }
    for (final list in state.memberTodos.values) {
      if (list.isNotEmpty) return list;
    }
    return const [];
  }

  /// 汇总所有活跃成员的后台任务与多级派发树（按任务 ID 去重并套用 10 分钟可见窗口）。
  (int, List<ChatTaskItem>) activeMemberTasks() {
    if (state.memberTasks.isEmpty) return (0, const []);
    var running = 0;
    final seen = <String>{};
    final raw = <ChatTaskItem>[];
    for (final st in state.memberTasks.values) {
      running += st.runningCount;
      for (final item in st.items) {
        if (item.id.isNotEmpty && !seen.add(item.id)) continue;
        raw.add(item);
      }
    }
    return (running, filterVisibleChatTasks(raw));
  }

  String activeContextMemberId() {
    final single = singleDirectBot;
    if (single != null && discText(single, 'id').isNotEmpty) {
      return discText(single, 'id');
    }
    if (state.memberContext.isNotEmpty) {
      return state.memberContext.keys.first;
    }
    for (final m in activeMembers) {
      if (discMine(m, widget.self) && discText(m, 'id').isNotEmpty) {
        return discText(m, 'id');
      }
    }
    return '';
  }

  DiscContextBrief? activeMemberContext() {
    final mid = activeContextMemberId();
    if (mid.isNotEmpty && state.memberContext.containsKey(mid)) {
      return state.memberContext[mid];
    }
    for (final brief in state.memberContext.values) {
      if (brief.known) return brief;
    }
    return null;
  }

  /// 返回当前本机正在运行的执行（优先单机器人），供输入卡红方块直停与忙碌入队判断。
  DiscJson? activeOwnExecution() {
    final single = singleDirectBot;
    final singleId = single == null ? '' : discText(single, 'id');
    DiscJson? fallback;
    for (final x in state.executions) {
      if (!discMine(x, widget.self)) continue;
      if (!const {'starting', 'running', 'waiting'}.contains(x['state'])) {
        continue;
      }
      if (singleId.isNotEmpty && discText(x, 'member') == singleId) return x;
      fallback ??= x;
    }
    return fallback;
  }

  bool get botWorking => writable && activeOwnExecution() != null;

  void syncDockStates() {
    final todos = activeMemberTodos();
    final todoSig = chatTodosSignature(todos);
    if (todos.isEmpty) {
      todosAutoHideTimer?.cancel();
      todosDismissedSig = '';
      todosAutoHideArmedSig = '';
    } else {
      if (todoSig != todosDismissedSig) {
        todosDismissedSig = '';
      }
      final allDone = todos.every((t) => t.status == 'completed');
      if (!allDone) {
        todosAutoHideTimer?.cancel();
        todosAutoHideArmedSig = '';
      } else if (todoSig != todosDismissedSig &&
          todoSig != todosAutoHideArmedSig) {
        // 仅在同签名首次全部完成时武装一次 4s 退场定时器，避免 2 秒轮询反复取消重设致永不退场。
        todosAutoHideTimer?.cancel();
        todosAutoHideArmedSig = todoSig;
        todosAutoHideTimer = Timer(const Duration(seconds: 4), () {
          if (mounted && chatTodosSignature(activeMemberTodos()) == todoSig) {
            setState(() {
              todosDismissedSig = todoSig;
              todosAutoHideArmedSig = '';
            });
          }
        });
      }
    }
    final (runningCount, visibleTasks) = activeMemberTasks();
    final taskSig = chatTasksSignature(runningCount, visibleTasks);
    if (taskSig != tasksDismissedSig) tasksDismissedSig = '';
    if (runningCount == 0 && visibleTasks.isNotEmpty) {
      if (tasksHadRunning || !tasksUserToggled) {
        tasksCollapsed = true;
        tasksUserToggled = false;
      }
    } else if (runningCount > 0 && !tasksHadRunning) {
      tasksCollapsed = false;
      tasksUserToggled = false;
    }
    tasksHadRunning = runningCount > 0;
  }

  void clearCompletedDocksOnSend() {
    final (runningCount, visibleTasks) = activeMemberTasks();
    if (runningCount == 0 && visibleTasks.isNotEmpty) {
      tasksDismissedSig = chatTasksSignature(0, visibleTasks);
    }
    final todos = activeMemberTodos();
    if (todos.isNotEmpty && todos.every((t) => t.status == 'completed')) {
      todosAutoHideTimer?.cancel();
      todosAutoHideArmedSig = '';
      todosDismissedSig = chatTodosSignature(todos);
    }
  }

  /// 直接软停当前运行中的机器人执行（无确认弹框）。
  Future<void> softStopBot() async {
    final exec = activeOwnExecution();
    if (exec == null || stopping || !writable) return;
    setState(() => stopping = true);
    try {
      await widget.api.call('stop', {'execution': discText(exec, 'id')});
      await state.poll();
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      if (mounted) setState(() => stopping = false);
    }
  }

  Future<void> discQueueSendNow(DiscJson draft) async {
    final id = discText(draft, 'id');
    if (!writable || id.isEmpty || queueBusyIds.contains(id)) return;
    setState(() => queueBusyIds.add(id));
    try {
      final res = await widget.api.call('queue.sendNow', {
        'discussion': widget.room,
        'id': id,
      });
      if (!mounted) return;
      state.applyQueueSnapshot(res);
      unawaited(latest());
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      if (mounted) setState(() => queueBusyIds.remove(id));
    }
  }

  Future<void> discQueueRecall(DiscJson draft) async {
    final id = discText(draft, 'id');
    if (!writable || id.isEmpty || queueBusyIds.contains(id)) return;
    setState(() => queueBusyIds.add(id));
    try {
      final res = await widget.api.call('queue.recall', {
        'discussion': widget.room,
        'id': id,
      });
      if (!mounted) return;
      state.applyQueueSnapshot(res);
      final item = discMap(res['item']).isNotEmpty
          ? discMap(res['item'])
          : draft;
      final token = discText(res, 'recalledToken');
      final body = discText(item, 'body');
      final merged = [
        if (body.isNotEmpty) body,
        if (input.text.isNotEmpty) input.text,
      ].join('\n');
      final restored = <DiscJson>[
        if (token.isNotEmpty)
          for (final a in discList(item['attachments']))
            if (discText(a, 'id').isNotEmpty)
              {
                'token': token,
                'attachmentId': discText(a, 'id'),
                'name': discText(a, 'name'),
                'type': discText(a, 'type'),
                'size': discInt(a, 'size'),
              },
      ];
      setState(() {
        input.value = TextEditingValue(
          text: merged,
          selection: TextSelection.collapsed(offset: merged.length),
        );
        if (quote.isEmpty && discText(item, 'quote').isNotEmpty) {
          quote = discText(item, 'quote');
        }
        if (item['syncToLark'] == true && isLarkGroup) {
          syncToLark = true;
        }
        if (restored.isNotEmpty) {
          recalledAttachments.insertAll(0, restored);
        }
        clientId = '';
      });
      scheduleSave();
      focus.requestFocus();
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      if (mounted) setState(() => queueBusyIds.remove(id));
    }
  }

  Future<void> discQueueRemove(DiscJson draft) async {
    final id = discText(draft, 'id');
    if (!writable || id.isEmpty || queueBusyIds.contains(id)) return;
    setState(() => queueBusyIds.add(id));
    try {
      final res = await widget.api.call('queue.remove', {
        'discussion': widget.room,
        'id': id,
      });
      if (!mounted) return;
      state.applyQueueSnapshot(res);
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      if (mounted) setState(() => queueBusyIds.remove(id));
    }
  }

  Future<void> discQueueResume() async {
    if (!writable || queueResuming) return;
    setState(() => queueResuming = true);
    try {
      final res = await widget.api.call('queue.resume', {
        'discussion': widget.room,
      });
      if (!mounted) return;
      state.applyQueueSnapshot(res);
      unawaited(state.poll());
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      if (mounted) setState(() => queueResuming = false);
    }
  }

  Future<void> openDiscQueueLightbox(DiscJson draft, int thumbIndex) async {
    final draftId = discText(draft, 'id');
    final images = [
      for (final a in discList(draft['attachments']))
        if (discText(a, 'type').startsWith('image/') ||
            isImageFile(discText(a, 'name')))
          a,
    ];
    if (draftId.isEmpty || images.isEmpty) return;
    final attIds = [for (final a in images) discText(a, 'id')];
    await showChatImageLightbox(
      context,
      initialIndex: thumbIndex.clamp(0, images.length - 1),
      images: [
        for (final a in images)
          ChatLightboxImage(
            label: discText(a, 'name'),
            loadFull: () async {
              try {
                return await widget.api.download(
                  widget.room,
                  '',
                  discText(a, 'id'),
                  queueId: draftId,
                );
              } catch (_) {
                return null;
              }
            },
          ),
      ],
      onDelete: !writable
          ? null
          : (idx) async {
              if (idx < 0 || idx >= attIds.length) return false;
              final attId = attIds[idx];
              try {
                final res = await widget.api.call('queue.remove', {
                  'discussion': widget.room,
                  'id': draftId,
                  'attachmentId': attId,
                });
                if (!mounted) return false;
                attIds.removeAt(idx);
                state.applyQueueSnapshot(res);
                return true;
              } catch (e) {
                if (mounted) setState(() => error = e);
                return false;
              }
            },
    );
  }

  Future<void> openDiscContextSheet() async {
    final memberId = activeContextMemberId();
    final brief = activeMemberContext();
    final mem = memberId.isEmpty
        ? null
        : state.members
              .where((m) => discText(m, 'id') == memberId)
              .firstOrNull;
    final term = mem == null
        ? const <String, Object?>{}
        : discMap(mem['terminal']);
    final agent = [
      brief?.agent ?? '',
      if (mem != null) discText(mem, 'nativeAgent'),
      if (mem != null) discText(mem, 'agent'),
      discText(term, 'agent'),
    ].firstWhere((s) => s.isNotEmpty, orElse: () => '');
    final sessionId = [
      brief?.sessionId ?? '',
      if (mem != null) discText(mem, 'nativeSessionId'),
      if (mem != null) discText(mem, 'nativeSyncSessionId'),
      discText(term, 'sessionId'),
    ].firstWhere((s) => s.isNotEmpty, orElse: () => '');
    final transcriptPath = mem == null
        ? ''
        : discText(mem, 'nativeTranscriptPath');
    await showChatContextBreakdownSheet(
      context,
      model: widget.api.model,
      discussion: widget.room,
      member: memberId.isNotEmpty ? memberId : null,
      agent: agent.isNotEmpty ? agent : null,
      sessionId: sessionId.isNotEmpty ? sessionId : null,
      transcriptPath: transcriptPath.isNotEmpty ? transcriptPath : null,
      initial: brief?.toBreakdown(),
    );
  }

  void peekPermissionTerminal(String permId) {
    final perm = state.permissions
        .where((p) => discText(p, 'id') == permId)
        .firstOrNull;
    if (perm == null) return;
    final execId = discText(perm, 'execId');
    final exec = state.executions
        .where((x) => discText(x, 'id') == execId)
        .firstOrNull;
    if (exec != null && discText(exec, 'worker').isNotEmpty) {
      worker(exec);
      return;
    }
    final memberId = discText(perm, 'member');
    final mem = state.members
        .where((m) => discText(m, 'id') == memberId)
        .firstOrNull;
    if (mem != null && discText(mem, 'worker').isNotEmpty) {
      worker(mem);
    }
  }

  DiscFeedProjection currentFeed() => buildDiscFeedItems(
    messages: state.messages,
    executions: state.executions,
    permissions: state.permissions,
    live: state.live,
    progress: state.progress,
    self: widget.self,
    more: state.more,
    moreAfter: state.moreAfter,
    filter: turnFilter,
    expandedChatter: expandedChatter,
  );

  Future<void> loadBotMemory({bool force = false}) async {
    final botId = currentBotId;
    if (botId.isEmpty || memoryLoading || (!force && memoryLoaded)) return;
    memoryLoading = true;
    memoryError = '';
    memoryNotifier.value++;
    try {
      final mem = await widget.api.callRpc('bot.memory.get', {'id': botId});
      botMemory = discText(mem, 'content');
      try {
        final soul = await widget.api.callRpc('bot.soul.get', {'id': botId});
        botSoul = discText(soul, 'content');
      } catch (_) {}
      memoryLoaded = true;
    } catch (e) {
      memoryError = e.toString();
    } finally {
      memoryLoading = false;
      memoryNotifier.value++;
      if (mounted) setState(() {});
    }
  }

  Future<void> appendBotMemory(String note) async {
    final botId = currentBotId;
    final clean = note.trim();
    if (botId.isEmpty || clean.isEmpty || memorySaving) return;
    memorySaving = true;
    memoryError = '';
    memoryNotice = '';
    memoryNotifier.value++;
    try {
      // 直接走服务端带锁去重的 append 模式，避免用本地旧缓存整篇覆写后台新写入的记忆。
      final saved = await widget.api.callRpc('bot.memory.set', {
        'id': botId,
        'mode': 'append',
        'content': clean,
      });
      botMemory = discText(saved, 'content');
      memoryLoaded = true;
      memoryQuickInput.clear();
      if (mounted) memoryNotice = context.l10n.discMemorySavedNotice;
    } catch (e) {
      memoryError = e.toString();
    } finally {
      memorySaving = false;
      memoryNotifier.value++;
      if (mounted) setState(() {});
    }
  }

  Future<void> setLarkSyncChatter(bool on) async {
    try {
      await widget.api.callRpc('lark.chat.sync.set', {
        'discussion': widget.room,
        'syncGroupChatter': on,
      });
      state.discussion['larkSyncChatter'] = on;
      if (mounted) setState(() {});
    } catch (e) {
      if (mounted) setState(() => error = e);
    }
  }

  Future<void> locate(String id) async {
    final gen = ++_scrollGen;
    if (turnFilter.isNotEmpty) {
      setState(() => turnFilter = '');
    }
    await state.page(message: id);
    if (!mounted) return;
    if (state.error == null) _resetPagingErrors();
    if (gen != _scrollGen) return;
    await WidgetsBinding.instance.endOfFrame;
    if (!mounted || gen != _scrollGen) return;
    var items = currentFeed().items;
    var index = items.indexWhere(
      (it) => it.kind == DiscFeedItemKind.message && it.msg?['id'] == id,
    );
    if (index < 0) {
      final group = items
          .where(
            (it) =>
                (it.kind == DiscFeedItemKind.chatterGroup ||
                    it.kind == DiscFeedItemKind.silentGroup) &&
                it.msgIds.contains(id),
          )
          .firstOrNull;
      if (group != null && !expandedChatter.contains(group.key)) {
        setState(() => expandedChatter.add(group.key));
        await WidgetsBinding.instance.endOfFrame;
        if (!mounted || gen != _scrollGen) return;
        items = currentFeed().items;
        index = items.indexWhere(
          (it) => it.kind == DiscFeedItemKind.message && it.msg?['id'] == id,
        );
      }
    }
    if (index >= 0 && scroll.hasClients && gen == _scrollGen) {
      final listIndex = items.length - 1 - index;
      // 倒序列表主轴向上，alignment=1 + viewportDimension 将目标消息顶边对齐到视口顶边，
      // 避免长消息跳到结尾或回合提问贴底遮住下方回复。
      await observer.jumpTo(
        index: listIndex,
        alignment: 1.0,
        offset: (_) => scroll.position.viewportDimension,
      );
    }
  }

  /// 更早的消息追加在倒序列表尾部（视觉顶部），常规情况不移动偏移；若触发 500 条滑窗尾部裁剪，
  /// 由 [changed] 里的 [chatObserver.standby] 自动按参照行补偿视口。
  Future<void> earlier({bool manual = false}) async {
    if (state.loading || !state.more) return;
    if (!manual &&
        _earlierRetryAt != null &&
        DateTime.now().isBefore(_earlierRetryAt!)) {
      return;
    }
    if (manual) {
      _earlierRetryAt = null;
      _autoBackfillPages = 0;
    }
    if (_earlierFailed && mounted) {
      setState(() => _earlierFailed = false);
    }
    final beforeCount = state.messages.length;
    final gen = ++_scrollGen;
    await state.page(before: state.first);
    if (!mounted) return;
    if (state.error != null) {
      _earlierRetryAt = DateTime.now().add(const Duration(seconds: 3));
      setState(() => _earlierFailed = true);
      return;
    }
    _earlierRetryAt = null;
    if (_earlierFailed) setState(() => _earlierFailed = false);
    if (gen == _scrollGen) scrolled();
    if (state.messages.length > beforeCount) {
      _backfillEarlierIfUnderfilled();
    }
  }

  /// 历史窗口加载更新的一页后，将上一页最后一条消息对齐到视口顶部，避免倒序下直接跳到新 50 条最底跳过中间内容。
  Future<void> newer({bool manual = false}) async {
    if (state.loading || !state.moreAfter) return;
    if (!manual &&
        _newerRetryAt != null &&
        DateTime.now().isBefore(_newerRetryAt!)) {
      return;
    }
    if (manual) {
      _newerRetryAt = null;
    }
    if (_newerFailed && mounted) {
      setState(() => _newerFailed = false);
    }
    final gen = ++_scrollGen;
    final wasBottom = atBottom;
    final anchorId = state.messages.isEmpty
        ? ''
        : discText(state.messages.last, 'id');
    await state.page(after: state.last);
    if (!mounted) return;
    if (state.error != null) {
      _newerRetryAt = DateTime.now().add(const Duration(seconds: 3));
      setState(() => _newerFailed = true);
      return;
    }
    _newerRetryAt = null;
    if (_newerFailed) setState(() => _newerFailed = false);
    if (gen != _scrollGen) return;
    // 下滑自动预加载（非手动且未贴底）由 changed() 里的 chatObserver.standby 原地锚定，
    // 绝不跳到旧末条以免跳过整屏未读消息；仅手动点击或贴底触发时才将旧末条对齐到视口顶部。
    if (manual || wasBottom) {
      await WidgetsBinding.instance.endOfFrame;
      if (!mounted || gen != _scrollGen || !scroll.hasClients) return;
      if (anchorId.isNotEmpty) {
        final items = currentFeed().items;
        final feedIdx = items.indexWhere(
          (it) =>
              (it.kind == DiscFeedItemKind.message &&
                  it.msg?['id'] == anchorId) ||
              it.msgIds.contains(anchorId),
        );
        if (feedIdx >= 0) {
          final listIndex = items.length - 1 - feedIdx;
          await observer.jumpTo(
            index: listIndex,
            alignment: 1.0,
            offset: (_) => scroll.position.viewportDimension,
          );
        }
      }
    }
    if (mounted && gen == _scrollGen) scrolled();
  }

  Future<void> openSnippets() async {
    if (!writable || pending != null || sending || uploading || voice.isBusy) {
      return;
    }
    final picked = await showSnippetsSheet(
      context,
      model: widget.api.model,
      allowSend: writable && pending == null && !sending && !uploading,
    );
    if (!mounted || picked == null) return;
    final clean = picked.text.trim();
    if (clean.isEmpty) return;
    if (!picked.send) {
      _insertSnippetToInput(clean);
      return;
    }
    await sendSnippetDirect(clean);
  }

  void _insertSnippetToInput(String text) {
    final sel = input.selection;
    final cur = input.text;
    final start = sel.isValid ? sel.start.clamp(0, cur.length) : cur.length;
    final end = sel.isValid ? sel.end.clamp(start, cur.length) : cur.length;
    final nextText = cur.replaceRange(start, end, text);
    input.value = TextEditingValue(
      text: nextText,
      selection: TextSelection.collapsed(offset: start + text.length),
    );
    clientId = '';
    setState(() {});
    scheduleSave();
  }

  /// 直发纯文本提示词片段：独立请求，绝不改写或清空用户未发草稿与附件；飞书群同步开启时弹二次确认。
  Future<void> sendSnippetDirect(String text) async {
    final clean = text.trim();
    if (clean.isEmpty) return;
    if (!writable || pending != null || sending || uploading || voice.isBusy) {
      return;
    }
    if (answering.isEmpty && canResetBotChat && clean == '/new') {
      _insertSnippetToInput(clean);
      return;
    }
    if (answering.isEmpty && isLarkGroup && syncToLark) {
      final l = context.l10n;
      final ok = await showPosseConfirm(
        context,
        title: l.snippetsSendLarkTitle,
        body: l.snippetsSendLarkBody,
        confirm: l.snippetsSend,
      );
      if (!ok || !mounted || !writable || pending != null || sending) return;
    }
    setState(() {
      sending = true;
      error = null;
    });
    final directClientId = discRequestId();
    final isAnswer = answering.isNotEmpty;
    final directBot = singleDirectBot;
    final targetId = directBot == null ? '' : discText(directBot, 'id');
    final payload = isAnswer
        ? <String, Object?>{
            'question': answering,
            'body': clean,
            'clientId': directClientId,
          }
        : <String, Object?>{
            'discussion': widget.room,
            'body': clean,
            'target': targetId,
            'clientId': directClientId,
            if (isLarkGroup && syncToLark) 'syncToLark': true,
          };
    try {
      await widget.api.call(isAnswer ? 'answer' : 'post', payload);
      if (!mounted) return;
      setState(() {
        sending = false;
        if (isAnswer) {
          answering = '';
          answerTo = '';
        }
      });
      await latest();
    } catch (e) {
      if (!mounted) return;
      setState(() {
        sending = false;
        error = friendlyError(e, context.l10n);
      });
    }
  }

  Future<void> send() async {
    if (sending || !writable || uploading) return;
    final hasAnyAttachments =
        attachments.isNotEmpty || recalledAttachments.isNotEmpty;
    if (pending == null &&
        input.text.trim().isEmpty &&
        (answering.isNotEmpty || !hasAnyAttachments)) {
      return;
    }
    if (pending == null &&
        answering.isEmpty &&
        !hasAnyAttachments &&
        canResetBotChat &&
        input.text.trim() == '/new') {
      setState(() {
        input.clear();
        _lastInputText = '';
        quote = '';
        clientId = '';
        error = null;
      });
      await save();
      await resetBotChat();
      return;
    }
    clearCompletedDocksOnSend();
    final l = context.l10n;
    final directBot = singleDirectBot;
    final targetId = directBot == null ? '' : discText(directBot, 'id');
    // P0-2：统一拦截召回附件能力，无论空闲或忙碌绝不对不支持 chatQueue 的老常驻进程直调 discussion.post（防静默丢图）。
    final hasRecalled = answering.isEmpty && recalledAttachments.isNotEmpty;
    final knownQueueUnsupported =
        discQueueUnsupported ||
        (widget.api.model.hostStatus != null &&
            !widget.api.model.supportsChatQueue);
    if (pending == null && hasRecalled && knownQueueUnsupported) {
      setState(() => error = l.chatQueueRecalledOldDesktop);
      return;
    }
    // 忙碌、暂停、队列非空，或携带召回附件且宿主机能力尚未探明时走 discussion.queue.enqueue；
    // 遇老常驻进程 method_not_found 时：无召回附件降级回 discussion.post，有召回附件保留草稿报错。
    final shouldQueue =
        pending == null &&
        answering.isEmpty &&
        (activeOwnExecution() != null ||
            state.queuePaused ||
            state.queuedDrafts.isNotEmpty ||
            (hasRecalled && widget.api.model.hostStatus == null));
    if (shouldQueue) {
      if (knownQueueUnsupported) {
        if (hasRecalled) {
          setState(() => error = l.chatQueueRecalledOldDesktop);
          return;
        }
      } else {
        setState(() {
          sending = true;
          error = null;
        });
        clientId = clientId.isEmpty ? discRequestId() : clientId;
        await save();
        final queuePayload = <String, Object?>{
          'discussion': widget.room,
          'body': input.text,
          'quote': quote,
          'target': targetId,
          'clientId': clientId,
          if (isLarkGroup && syncToLark) 'syncToLark': true,
          if (attachments.isNotEmpty)
            'attachments': attachments
                .map((a) => {'staged': a['staged'], 'name': a['name']})
                .toList(),
          if (recalledAttachments.isNotEmpty)
            'recalledAttachments': recalledAttachments
                .map(
                  (r) => {
                    'token': discText(r, 'token'),
                    'attachmentId': discText(r, 'attachmentId'),
                  },
                )
                .toList(),
        };
        var fallbackToPost = false;
        try {
          final res = await widget.api.call('queue.enqueue', queuePayload);
          if (!mounted) return;
          state.applyQueueSnapshot(res);
          setState(() {
            input.clear();
            _lastInputText = '';
            quote = '';
            attachments = [];
            recalledAttachments = [];
            localFiles.clear();
            attachmentPreviews.clear();
            clientId = '';
          });
          await save();
          return;
        } on RpcException catch (e) {
          if (e.missingMethod) {
            discQueueUnsupported = true;
            clientId = '';
            await save();
            if (hasRecalled) {
              if (mounted) {
                setState(() => error = l.chatQueueRecalledOldDesktop);
              }
              return;
            }
            fallbackToPost = true;
          } else if (e.code == 'upload_expired') {
            await _reuploadExpiredAttachments();
            return;
          } else {
            if (!discResultUnknown(e)) {
              clientId = '';
              await save();
            }
            if (mounted) setState(() => error = e);
            return;
          }
        } catch (e) {
          if (!discResultUnknown(e)) {
            clientId = '';
            await save();
          }
          if (mounted) setState(() => error = e);
          return;
        } finally {
          if (mounted && !fallbackToPost) setState(() => sending = false);
        }
        if (mounted) setState(() => sending = false);
      }
    }
    setState(() {
      sending = true;
      error = null;
    });
    clientId = clientId.isEmpty ? discRequestId() : clientId;
    pending ??= answering.isNotEmpty
        ? {'question': answering, 'body': input.text, 'clientId': clientId}
        : {
            'discussion': widget.room,
            'body': input.text,
            'quote': quote,
            'target': targetId,
            'clientId': clientId,
            if (isLarkGroup && syncToLark) 'syncToLark': true,
            'attachments': attachments
                .map((a) => {'staged': a['staged'], 'name': a['name']})
                .toList(),
            if (recalledAttachments.isNotEmpty)
              'recalledAttachments': recalledAttachments
                  .map(
                    (r) => {
                      'token': discText(r, 'token'),
                      'attachmentId': discText(r, 'attachmentId'),
                    },
                  )
                  .toList(),
          };
    await save();
    try {
      final answered = pending!.containsKey('question');
      await widget.api.call(answered ? 'answer' : 'post', pending!);
      if (!mounted) return;
      setState(() {
        input.clear();
        _lastInputText = '';
        quote = '';
        answering = '';
        answerTo = '';
        // 回答不带附件：已选的附件留在草稿里，下一条发言再发
        if (!answered) {
          attachments = [];
          recalledAttachments = [];
          localFiles.clear();
          attachmentPreviews.clear();
        }
        clientId = '';
        pending = null;
      });
      await save();
      await latest();
    } catch (e) {
      if (!mounted) return;
      if (e is RpcException && e.code == 'upload_expired') {
        await _reuploadExpiredAttachments();
      } else {
        setState(() {
          error = e;
          // 电脑明确拒绝了（没有收下）：输入框放开，改了再发换一个请求 ID；结果不明时锁着，原样重试
          if (!discResultUnknown(e)) {
            pending = null;
            clientId = '';
          }
        });
        await save();
      }
    } finally {
      if (mounted) setState(() => sending = false);
    }
  }

  /// 暂存上传过期时仅替换 `staged` 凭据（供 `post` 与 `queue.enqueue` 共同复用）。
  Future<void> _reuploadExpiredAttachments() async {
    final fresh = <DiscJson>[];
    final freshFiles = <String, XFile>{};
    final freshPreviews = <String, Uint8List>{};
    void abortFresh() {
      for (final u in fresh) {
        final sid = discText(u, 'staged');
        if (sid.isEmpty) continue;
        unawaited(
          widget.api
              .call('upload.abort', {'staged': sid})
              .catchError((Object _) => <String, Object?>{}),
        );
      }
    }

    try {
      var previewBudget = maxTrayPreviewBytes;
      for (final a in attachments) {
        final oldStaged = discText(a, 'staged');
        var file = localFiles[oldStaged];
        if (file == null || !await File(file.path).exists()) {
          if (!mounted) {
            abortFresh();
            return;
          }
          final ok = await showPosseConfirm(
            context,
            title: discText(a, 'name'),
            body: context.l10n.discDraftFilesExpired,
            confirm: context.l10n.discAddFile,
          );
          if (!ok || !mounted) {
            abortFresh();
            return;
          }
          file = await openFile();
        }
        if (file == null) {
          abortFresh();
          return;
        }
        if (await file.length() != discInt(a, 'size') ||
            (await sha256.bind(file.openRead()).first).toString() != a['sha']) {
          throw RpcException('discussion_reselect', '');
        }
        final uploaded = await widget.api.upload(
          file,
          (_) {},
          keepResumable: () => !mounted,
        );
        final newStaged = discText(uploaded, 'staged');
        fresh.add(uploaded);
        freshFiles[newStaged] = file;
        final existing = attachmentPreviews[oldStaged];
        if (existing != null && existing.isNotEmpty) {
          freshPreviews[newStaged] = existing;
          previewBudget -= existing.length;
        } else {
          final bytes = await readImagePreviewBytes(
            file,
            remainingBudget: previewBudget,
          );
          if (bytes != null && bytes.isNotEmpty) {
            freshPreviews[newStaged] = bytes;
            previewBudget -= bytes.length;
          }
        }
      }
      if (!mounted) {
        abortFresh();
        return;
      }
      setState(() {
        attachments = fresh;
        localFiles
          ..clear()
          ..addAll(freshFiles);
        attachmentPreviews
          ..clear()
          ..addAll(freshPreviews);
        if (pending != null) {
          pending!['attachments'] = fresh
              .map((a) => {'staged': a['staged'], 'name': a['name']})
              .toList();
        }
      });
      await save();
    } catch (retryError) {
      abortFresh();
      if (mounted) setState(() => error = retryError);
    }
  }

  Future<void> attach({bool photo = false}) async {
    if (attaching ||
        uploading ||
        sending ||
        pending != null ||
        !writable ||
        answering.isNotEmpty) {
      return;
    }
    const maxAttachments = 10;
    final roomBefore =
        maxAttachments - attachments.length - recalledAttachments.length;
    if (roomBefore <= 0) {
      setState(() => error = RpcException('discussion_file_limit', ''));
      return;
    }
    setState(() => attaching = true);
    try {
      final List<XFile> picked;
      if (photo) {
        picked = await pickGalleryMedia(limit: roomBefore);
      } else {
        final ask = await askFileSource(context);
        if (ask == null || !mounted) return;
        picked = await pickAskedFiles(ask, limit: roomBefore);
      }
      if (picked.isEmpty ||
          !mounted ||
          !writable ||
          pending != null ||
          sending ||
          answering.isNotEmpty) {
        return;
      }
      final remaining =
          maxAttachments - attachments.length - recalledAttachments.length;
      if (remaining <= 0) {
        setState(() => error = RpcException('discussion_file_limit', ''));
        return;
      }
      final overflow = picked.length > remaining;
      final files = overflow ? picked.take(remaining).toList() : picked;
      setState(() {
        uploading = true;
        uploadIndex = 0;
        uploadCount = files.length;
        progress = 0;
        error = null;
      });
      try {
        for (final (i, file) in files.indexed) {
          if (!mounted ||
              !writable ||
              pending != null ||
              attachments.length + recalledAttachments.length >=
                  maxAttachments) {
            return;
          }
          setState(() {
            uploadIndex = i;
            progress = 0;
          });
          final result = await widget.api.upload(
            file,
            (v) {
              if (mounted) setState(() => progress = v);
            },
            keepResumable: () => !mounted,
          );
          if (!mounted) return;
          final staged = discText(result, 'staged');
          await cacheAttachmentPreview(staged, file);
          if (!mounted) return;
          setState(() {
            attachments.add(result);
            localFiles[staged] = file;
            if (pending == null) clientId = '';
          });
          scheduleSave();
        }
        if (overflow && mounted) {
          setState(() => error = RpcException('discussion_file_limit', ''));
        }
      } finally {
        if (mounted) setState(() => uploading = false);
      }
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      if (mounted) setState(() => attaching = false);
    }
  }

  int previewBytesTotal() {
    var total = 0;
    for (final b in attachmentPreviews.values) {
      total += b.length;
    }
    return total;
  }

  Future<void> cacheAttachmentPreview(String staged, XFile file) async {
    if (staged.isEmpty) return;
    final remaining = maxTrayPreviewBytes - previewBytesTotal();
    final bytes = await readImagePreviewBytes(file, remainingBudget: remaining);
    if (bytes != null && bytes.isNotEmpty) {
      attachmentPreviews[staged] = bytes;
    }
  }

  Future<void> removeAttachment(DiscJson a) async {
    final staged = discText(a, 'staged');
    setState(() {
      attachments.remove(a);
      localFiles.remove(staged);
      attachmentPreviews.remove(staged);
      if (pending == null) clientId = '';
    });
    scheduleSave();
    try {
      await widget.api.call('upload.abort', {'staged': a['staged']});
    } catch (e) {
      if (mounted) setState(() => error = e);
    }
  }

  /// 正在下载的附件（消息 ID 加附件 ID）：连点只下一份，不叠多个预览
  final _downloading = <String>{};

  Future<void> download(DiscJson m, DiscJson a) async {
    final key = '${discText(m, 'id')}/${discText(a, 'id')}';
    if (!_downloading.add(key)) return;
    Directory? dir;
    try {
      final bytes = await widget.api.download(
        widget.room,
        discText(m, 'id'),
        discText(a, 'id'),
      );
      if (!mounted) return;
      if (discText(a, 'type').startsWith('image/')) {
        final saveImage = await showPosseDialog<bool>(
          context: context,
          builder: (_) => AlertDialog(
            title: Text(
              discText(a, 'name'),
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
            ),
            content: InteractiveViewer(
              child: Image.memory(
                bytes,
                errorBuilder: (_, _, _) => Text(context.l10n.discDownloadError),
              ),
            ),
            actions: [
              TextButton(
                onPressed: () => Navigator.pop(context, false),
                child: Text(context.l10n.discClose),
              ),
              TextButton(
                onPressed: () => Navigator.pop(context, true),
                child: Text(context.l10n.discSave),
              ),
            ],
          ),
        );
        if (!mounted || saveImage != true) return;
      }
      dir = await Directory.systemTemp.createTemp('posse-disc-');
      final file = File('${dir.path}/attachment');
      await file.writeAsBytes(bytes);
      if (mounted) await saveToPhone(context, file, discText(a, 'name'));
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      _downloading.remove(key);
      await dir?.delete(recursive: true);
    }
  }

  Future<void> report(DiscJson message) async {
    try {
      final bytes = await widget.api.download(
        widget.room,
        discText(message, 'id'),
        '',
        report: true,
      );
      if (!mounted) return;
      await showPosseDialog<void>(
        context: context,
        builder: (dialog) => AlertDialog(
          title: Text(context.l10n.discReport),
          content: SizedBox(
            width: MediaQuery.sizeOf(context).width,
            height: MediaQuery.sizeOf(context).height * 0.6,
            child: SingleChildScrollView(
              child: SelectionArea(
                child: MarkdownView(utf8.decode(bytes, allowMalformed: true)),
              ),
            ),
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(dialog),
              child: Text(context.l10n.discClose),
            ),
          ],
        ),
      );
    } catch (e) {
      if (mounted) setState(() => error = e);
    }
  }

  /// 正在提交裁决的权限 ID，防连点重复发出 permission.decide。
  final _decidingPerms = <String>{};

  Future<void> decidePermission(String permId, String behavior) async {
    if (permId.isEmpty || !writable || _decidingPerms.contains(permId)) return;
    setState(() => _decidingPerms.add(permId));
    try {
      await action('permission.decide', {
        'permId': permId,
        'behavior': behavior,
      });
    } finally {
      if (mounted) setState(() => _decidingPerms.remove(permId));
    }
  }

  Future<void> action(
    String method,
    DiscJson params, {
    String? title,
    String? body,
    String? confirm,
  }) async {
    if (title != null &&
        !await showPosseConfirm(
          context,
          title: title,
          body: body,
          // 确认按钮写这个操作本身（归档、分享、移除……），不写通用的「保存」
          confirm: confirm ?? title,
          tone: ConfirmTone.warning,
        )) {
      return;
    }
    try {
      await widget.api.call(method, params);
      await state.poll();
    } catch (e) {
      if (!mounted) return;
      // 操作没成（比如要停的那轮已经结束）是一次性的提示，过一会儿自己消失
      setState(() => error = e);
      Timer(noticeLife, () {
        if (mounted && identical(error, e)) setState(() => error = null);
      });
    }
  }

  /// 点问题的一个选项：直接用这段文字回答，不动输入框里的草稿。
  /// clientId 按问题和选项固定：响应丢了再点一次，电脑认回已经写入的答案。
  Future<void> answerChoice(DiscJson m, int index) async {
    final choices = discStrings(m['choices']);
    if (sending || pending != null || index >= choices.length) return;
    final question = discText(m, 'question');
    setState(() {
      sending = true;
      error = null;
    });
    try {
      await widget.api.call('answer', {
        'question': question,
        'body': choices[index],
        'clientId': 'choice-$question-$index',
      });
      if (!mounted) return;
      if (answering == question) {
        setState(() {
          answering = '';
          answerTo = '';
        });
        await save();
      }
      await latest();
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      if (mounted) setState(() => sending = false);
    }
  }

  /// 切换多选题的某一项勾选。
  void toggleMultiChoice(String question, int index) {
    setState(() {
      final picked = multiSelected.putIfAbsent(question, () => <int>{});
      if (!picked.remove(index)) {
        picked.add(index);
      }
    });
  }

  /// 打开多选题的可选附言弹窗，避开 ListView.builder 内每秒重绘与长按手势冲突；
  /// 控制器由弹窗自身 StatefulWidget 持有并在退场动画结束销毁。
  Future<void> editMultiNote(DiscJson m) async {
    final question = discText(m, 'question');
    final saved = await showPosseDialog<String>(
      context: context,
      builder: (_) => _MultiNoteDialog(
        initial: multiNotes[question] ?? '',
        title: context.l10n.discMultiAddNote,
        hint: context.l10n.discMultiNoteHint,
        cancelLabel: context.l10n.commonCancel,
        saveLabel: context.l10n.commonSave,
      ),
    );
    if (saved == null || !mounted || isQuestionAnswered(question)) return;
    setState(() {
      final trimmed = saved.trim();
      if (trimmed.isEmpty) {
        multiNotes.remove(question);
      } else {
        multiNotes[question] = trimmed;
      }
    });
  }

  /// 提交多选题的勾选项与可选附言，clientId 用定长摘要保重试幂等且不超长。
  Future<void> answerMulti(DiscJson m) async {
    final choices = discStrings(m['choices']);
    final question = discText(m, 'question');
    final body = formatMultiAnswer(
      choices,
      multiSelected[question] ?? const <int>{},
      multiNotes[question] ?? '',
    );
    if (sending || pending != null || body.isEmpty) return;
    final digest = sha256.convert(utf8.encode(body)).toString().substring(0, 16);
    setState(() {
      sending = true;
      error = null;
    });
    try {
      await widget.api.call('answer', {
        'question': question,
        'body': body,
        'clientId': 'multi-$question-$digest',
      });
      if (!mounted) return;
      setState(() {
        multiSelected.remove(question);
        multiNotes.remove(question);
        if (answering == question) {
          answering = '';
          answerTo = '';
        }
      });
      await save();
      await latest();
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      if (mounted) setState(() => sending = false);
    }
  }

  /// 点「回答」：输入框换成回答这个问题，发出去走 answer。
  void answer(DiscJson m) {
    // 上一条还没确认发没发出去时不能换成回答：重试发的仍是那一条
    if (pending != null) return;
    update(() {
      answering = discText(m, 'question');
      answerTo = discAuthorName(m);
      quote = '';
    });
    focus.requestFocus();
    scheduleSave();
  }

  void worker(DiscJson row) {
    final rawWorktree = discText(row, 'workspaceId'),
        terminal = discText(row, 'worker');
    if (rawWorktree.isEmpty ||
        terminal.isEmpty ||
        !discMine(row, widget.self)) {
      return;
    }
    final worktree =
        widget.api.model.worktrees
            .where((w) => w.id == rawWorktree || w.workspaceId == rawWorktree)
            .firstOrNull
            ?.id ??
        rawWorktree;
    // 执行行（Execution）不含 name 字段，只带 member ID，从成员列表反查展示名。
    var title = discText(row, 'name');
    if (title.isEmpty) {
      final memberId = discText(row, 'member');
      if (memberId.isNotEmpty) {
        final member = state.members
            .where((m) => discText(m, 'id') == memberId)
            .firstOrNull;
        if (member != null) title = discText(member, 'name');
      }
    }
    final agent = discText(row, 'agent');
    if (title.isEmpty) title = agent;
    final taskId = discText(row, 'taskId');
    openSession(
      context,
      widget.api.model,
      SessionTab(
        worktreeId: worktree,
        terminalId: terminal,
        title: title,
        agent: agent.isEmpty ? null : agent,
        taskId: taskId.isEmpty ? null : taskId,
        unlisted: true,
      ),
    );
  }

  /// 编辑自己的 Agent。编辑页下面的打开终端、继续、重启在这里做。
  Future<void> member(DiscJson row) async {
    final l = context.l10n;
    final live =
        discText(row, 'worker').isNotEmpty &&
        !['gone', 'shell', null].contains(state.live[discText(row, 'worker')]);
    final picked = await openMemberPage(
      context,
      api: widget.api,
      discussion: widget.room,
      member: row,
      workspace: discText(row, 'workspaceId').isNotEmpty
          ? discText(row, 'workspaceId')
          : discText(state.discussion, 'workspaceId'),
      project: discText(state.discussion, 'projectId').isEmpty
          ? null
          : discText(state.discussion, 'projectId'),
      members: activeMembers,
      live: live,
      resumable: [
        'connection to the host was lost; confirm to continue',
        'daemon restarted',
      ].contains(row['paused']),
    );
    if (!mounted) return;
    switch (picked) {
      case MemberOutcome.open:
        worker(row);
      case MemberOutcome.resume:
        await action('member.restart', {'member': row['id']});
      case MemberOutcome.restart:
        await action('member.restart', {
          'member': row['id'],
        }, title: l.discRestart);
      case MemberOutcome.saved || null:
        await state.poll();
    }
  }

  /// 顶栏的搜索：提交后列出命中的消息，点一条退出搜索并跳过去。
  Future<void> runSearch(String query) async {
    if (query.trim().isEmpty) return;
    // 只认最后一次搜索的结果：取消后、换了词之后回来的旧结果丢掉
    final gen = ++searchGen;
    setState(() => searchBusy = true);
    try {
      final result = await widget.api.call('search', {
        'discussion': widget.room,
        'query': query.trim(),
      });
      if (mounted && gen == searchGen) {
        setState(() => hits = discList(result['value']));
      }
    } catch (e) {
      if (mounted && gen == searchGen) setState(() => error = e);
    } finally {
      if (mounted && gen == searchGen) setState(() => searchBusy = false);
    }
  }

  void closeSearch() => setState(() {
    searchGen++;
    searchBusy = false;
    searching = false;
    hits = null;
    searchInput.clear();
  });

  String status(String value) {
    final l = context.l10n;
    return switch (value) {
      'queued' => l.discStateQueued,
      'held' => l.discStateHeld,
      'blocked' => l.discStateBlocked,
      'starting' => l.discStateStarting,
      'running' => l.discStateRunning,
      'waiting' => l.discStateWaiting,
      'done' => l.discStateDone,
      'failed' => l.discStateFailed,
      'interrupted' => l.discStateInterrupted,
      'stopped' => l.discStateStopped,
      'cancelled' => l.discStateCancelled,
      'merged' => l.discStateMerged,
      _ => value,
    };
  }

  /// 给 part 文件里的扩展用：setState 只能在 State 里调。
  void update(VoidCallback fn) {
    if (mounted) setState(fn);
  }

  String get unavailable {
    final l = context.l10n;
    return state.discussion['status'] == 'archived'
        ? l.discReadOnly
        : l.discOffline;
  }

  Future<void> editDraft() async {
    final l = context.l10n;
    if (!await showPosseConfirm(
          context,
          title: l.discEditDraft,
          body: l.discEditDraftWarning,
          confirm: l.discEditDraft,
          tone: ConfirmTone.warning,
        ) ||
        !mounted) {
      return;
    }
    setState(() {
      pending = null;
      clientId = '';
    });
    scheduleSave();
  }

  Widget searchResults() {
    final l = context.l10n;
    final c = PosseColors.of(context);
    final list = hits;
    if (searchBusy) return const Center(child: HexSpinner(size: Ic.hero));
    if (list == null) return const SizedBox.shrink();
    if (list.isEmpty) {
      return EmptyState(icon: Reicons.search, text: l.discNoHits);
    }
    return ListView(
      padding: const EdgeInsets.only(top: 8),
      children: [
        Section(
          children: [
            for (final m in list)
              RowTile(
                title: Text(
                  '${discAuthorName(m)}  ${stamp(m)}',
                  style: TextStyle(fontSize: Fs.small, color: c.muted),
                ),
                subtitle: Text(
                  plainSnippet(discText(m, 'body')),
                  maxLines: 3,
                  style: TextStyle(fontSize: Fs.body, color: c.text),
                ),
                chevron: false,
                onTap: () {
                  final id = discText(m, 'id');
                  closeSearch();
                  unawaited(locate(id));
                },
              ),
          ],
        ),
      ],
    );
  }

  Future<void> resetBotChat() async {
    if (resetting) return;
    final hasActive = state.executions.any(
      (x) => const {
        'queued',
        'starting',
        'running',
        'waiting',
        'blocked',
      }.contains(x['state']),
    );
    if (hasActive) {
      final l = context.l10n;
      final ok = await showPosseConfirm(
        context,
        title: l.botNewChat,
        body: l.botNewChatActiveConfirm,
        confirm: l.botNewChat,
      );
      if (!ok || !mounted) return;
    }
    resetting = true;
    final botId = discText(state.discussion, 'botId');
    try {
      final res = await widget.api.callRpc('bot.chat.reset', {
        if (botId.isNotEmpty) 'id': botId,
        'discussion': widget.room,
      });
      final nextDisc = discMap(res['discussion']);
      final nextKey = discText(nextDisc, 'key');
      if (!mounted) return;
      if (nextKey.isNotEmpty) {
        await Navigator.of(context).pushReplacement<void, void>(
          MaterialPageRoute(
            builder: (_) => DiscussionRoom(
              api: widget.api,
              room: nextKey,
              self: widget.self,
            ),
          ),
        );
      } else {
        Navigator.of(context).pop();
      }
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      resetting = false;
    }
  }

  Future<void> restartSession() async {
    if (resetting) return;
    final hasActive = state.executions.any(
      (x) => const {
        'queued',
        'held',
        'starting',
        'running',
        'waiting',
        'blocked',
      }.contains(x['state']),
    );
    var force = false;
    if (hasActive) {
      final l = context.l10n;
      final ok = await showPosseConfirm(
        context,
        title: l.discRestartSession,
        body: l.discRestartSessionActiveConfirm,
        confirm: l.discRestartSession,
      );
      if (!ok || !mounted) return;
      force = true;
    }
    resetting = true;
    try {
      await widget.api.callRpc('discussion.restart_session', {
        'discussion': widget.room,
        'force': force,
      });
      if (!mounted) return;
      final l = context.l10n;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(l.discRestartSessionDone)),
      );
      unawaited(poll());
    } catch (e) {
      if (!force &&
          mounted &&
          e.toString().contains('member has active or queued requests')) {
        resetting = false;
        final l = context.l10n;
        final ok = await showPosseConfirm(
          context,
          title: l.discRestartSession,
          body: l.discRestartSessionActiveConfirm,
          confirm: l.discRestartSession,
        );
        if (!ok || !mounted) return;
        resetting = true;
        try {
          await widget.api.callRpc('discussion.restart_session', {
            'discussion': widget.room,
            'force': true,
          });
          if (!mounted) return;
          ScaffoldMessenger.of(context).showSnackBar(
            SnackBar(content: Text(l.discRestartSessionDone)),
          );
          unawaited(poll());
        } catch (e2) {
          if (mounted) setState(() => error = e2);
        }
        return;
      }
      if (mounted) setState(() => error = e);
    } finally {
      resetting = false;
    }
  }

  bool get canRestartSession {
    if (!writable) return false;
    final host = discText(state.discussion, 'host');
    return activeMembers.any(
      (m) =>
          discMine(m, widget.self) ||
          (host.isNotEmpty && discText(m, 'owner') == host),
    );
  }

  bool get canResetBotChat =>
      writable &&
      (discText(state.discussion, 'botId').isNotEmpty ||
          state.discussion['lark'] == true);

  /// 是否为机器人管理的会话（1:1 机器人直聊或单机器人飞书群分身）。
  bool get isBotManagedRoom {
    final disc = state.discussion;
    if (discText(disc, 'botId').isNotEmpty) {
      return true;
    }
    if (disc['lark'] == true) {
      final ms = activeMembers;
      return ms.length == 1 && discText(ms.first, 'botId').isNotEmpty;
    }
    return false;
  }

  /// 返回当前机器人会话中本机存活的后台 worker 成员（用于顶栏一键切终端）。
  DiscJson? liveBotWorkerMember() {
    if (!isBotManagedRoom) return null;
    for (final m in activeMembers) {
      if (!discMine(m, widget.self)) continue;
      final wid = discText(m, 'worker');
      final wsId = discText(m, 'workspaceId');
      if (wid.isEmpty || wsId.isEmpty) continue;
      if (['gone', 'shell', null].contains(state.live[wid])) continue;
      return m;
    }
    return null;
  }

  /// 切换当前机器人并行会话绑定的工作项目/工作区（调用 bot.chat.workspace）。
  Future<void> switchBotWorkspace(BuildContext hostContext) async {
    final l = hostContext.l10n;
    final c = PosseColors.of(hostContext);
    final worktrees = widget.api.model.worktrees
        .where((w) => !w.isChat)
        .toList();
    if (worktrees.isEmpty) return;
    final curWsId = discText(state.discussion, 'workspaceId');
    final picked = await showModalBottomSheet<String>(
      context: hostContext,
      showDragHandle: true,
      builder: (sheetCtx) {
        return SafeArea(
          child: ListView(
            shrinkWrap: true,
            padding: const EdgeInsets.only(bottom: 16),
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 4, 16, 8),
                child: Text(
                  l.botsSwitchWorkspace,
                  style: TextStyle(
                    fontSize: Fs.title,
                    fontWeight: Fw.bold,
                    color: c.text,
                  ),
                ),
              ),
              for (final w in worktrees)
                ListTile(
                  leading: ReiconView(
                    Reicons.folder,
                    size: Ic.medium,
                    color: (w.id == curWsId || w.workspaceId == curWsId)
                        ? c.accent
                        : c.muted,
                  ),
                  title: Text(worktreeLabel(w, l)),
                  trailing: (w.id == curWsId || w.workspaceId == curWsId)
                      ? ReiconView(
                          Reicons.check,
                          size: Ic.small,
                          color: c.accent,
                        )
                      : null,
                  onTap: () => Navigator.of(sheetCtx).pop(w.id),
                ),
            ],
          ),
        );
      },
    );
    if (picked == null || picked.isEmpty) return;
    final pickedRow = worktrees.where((w) => w.id == picked).firstOrNull;
    if (picked == curWsId ||
        (pickedRow != null && pickedRow.workspaceId == curWsId)) {
      return;
    }
    try {
      final res = await widget.api.callRpc('bot.chat.workspace', {
        'discussion': widget.room,
        'workspaceId': picked,
      });
      await state.poll();
      if (!hostContext.mounted) return;
      final pending = res['pending'] == true;
      ScaffoldMessenger.of(hostContext).showSnackBar(
        SnackBar(
          content: Text(
            pending ? l.botsWorkspacePending : l.botsWorkspaceUpdated,
          ),
        ),
      );
    } catch (e) {
      if (mounted) setState(() => error = e);
    }
  }

  Widget _filterChip(String label, bool active, VoidCallback onTap) {
    final c = PosseColors.of(context);
    return GestureDetector(
      onTap: onTap,
      child: Container(
        padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 4),
        alignment: Alignment.center,
        decoration: BoxDecoration(
          color: active ? c.soft(c.accent) : c.wash,
          borderRadius: BorderRadius.circular(Rd.pill),
        ),
        child: Text(
          label,
          style: TextStyle(
            fontSize: Fs.small,
            fontWeight: active ? Fw.medium : Fw.body,
            color: active ? c.accent : c.muted,
          ),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final l = context.l10n;
    final c = PosseColors.of(context);
    final shownError = error ?? state.error;
    final title = discText(state.discussion, 'title');
    final feed = currentFeed();
    final items = feed.items;
    final turns = feed.turns;
    final showJumpBottom = !atBottom && items.isNotEmpty;
    // 与当帧实际渲染态对齐，避免从空筛选（ListView 卸载）切回长列表首帧 wasAtBottom 失步导致 ↓ 按钮不恢复。
    wasAtBottom = !showJumpBottom;
    final attentionCount = turns.where((t) => t.attention).length;
    final starredCount = turns.where((t) => t.starred).length;
    final showFilterBar =
        !searching &&
        (attentionCount > 0 ||
            starredCount > 0 ||
            turnFilter.isNotEmpty ||
            isLarkGroup ||
            currentBotId.isNotEmpty);
    final appBar = searching
        ? AppBar(
            automaticallyImplyLeading: false,
            titleSpacing: 16,
            title: TextField(
              controller: searchInput,
              autofocus: true,
              textInputAction: TextInputAction.search,
              onSubmitted: runSearch,
              style: TextStyle(fontSize: Fs.body, color: c.text),
              decoration: InputDecoration(
                hintText: l.discSearch,
                isDense: true,
                prefixIcon: ReiconView(
                  Reicons.search,
                  size: Ic.medium,
                  color: c.faint,
                ),
              ),
            ),
            actions: [
              TextButton(
                style: TextButton.styleFrom(
                  backgroundColor: Colors.transparent,
                  foregroundColor: c.accent,
                ),
                onPressed: closeSearch,
                child: Text(l.discCancel),
              ),
              const SizedBox(width: 8),
            ],
          )
        : AppBar(
            title: Text(title.isEmpty ? l.discTitle : title),
            actions: [
              if (liveBotWorkerMember() case final liveMem?)
                Builder(
                  builder: (_) {
                    final st = state.live[discText(liveMem, 'worker')];
                    final dotColor = st == 'waiting'
                        ? c.honey
                        : st == 'working'
                        ? c.accent
                        : null;
                    return IconButton(
                      key: const ValueKey('disc-topbar-terminal'),
                      tooltip: l.botsOpenTerminal,
                      onPressed: () => worker(liveMem),
                      icon: Stack(
                        clipBehavior: Clip.none,
                        children: [
                          const ReiconView(Reicons.terminal),
                          if (dotColor != null)
                            Positioned(
                              right: -2,
                              top: -2,
                              child: Container(
                                width: 7,
                                height: 7,
                                decoration: BoxDecoration(
                                  color: dotColor,
                                  shape: BoxShape.circle,
                                ),
                              ),
                            ),
                        ],
                      ),
                    );
                  },
                ),
              IconButton(
                tooltip: l.discSearch,
                onPressed: () => setState(() => searching = true),
                icon: const ReiconView(Reicons.search),
              ),
              IconButton(
                tooltip: l.discDetails,
                onPressed: details,
                icon: const ReiconView(Reicons.more),
              ),
            ],
          );
    return Scaffold(
      appBar: appBar,
      body: SideSafe(
        child: LayoutBuilder(
          builder: (context, bodyBox) {
            final safeBottom = MediaQuery.paddingOf(context).bottom;
            final topReserve =
                (shownError != null && !detailsOpen ? 52.0 : 0.0) +
                (showFilterBar ? 36.0 : 0.0);
            final locked = pending != null;
            final hasTrayAtts =
                answering.isEmpty &&
                (attachments.isNotEmpty || recalledAttachments.isNotEmpty);
            final composerReserve = !writable
                ? (68.0 + safeBottom)
                : (96.0 +
                      (!locked && answering.isEmpty && isLarkGroup
                          ? 32.0
                          : 0.0) +
                      (locked ? 40.0 : 0.0) +
                      (hasTrayAtts ? 76.0 : 0.0) +
                      (quote.isNotEmpty || answering.isNotEmpty ? 40.0 : 0.0) +
                      (input.text.contains('\n') || input.text.length > 40
                          ? 96.0
                          : 0.0) +
                      (voice.hasFailedRetry ? 48.0 : 0.0) +
                      safeBottom);
            final dockMaxHeight = max(
              0.0,
              min(
                bodyBox.maxHeight * 0.52,
                bodyBox.maxHeight - topReserve - composerReserve - 48.0,
              ),
            );
            return Column(
              children: [
            if (shownError != null && !detailsOpen)
              NoticeBar(
                friendlyError(shownError, l),
                onClose: () {
                  setState(() => error = null);
                  state.dismissError();
                },
              ),
            if (showFilterBar)
              SizedBox(
                height: 36,
                child: ListView(
                  scrollDirection: Axis.horizontal,
                  padding: const EdgeInsets.symmetric(
                    horizontal: 12,
                    vertical: 4,
                  ),
                  children: [
                    if (turns.isNotEmpty || turnFilter.isNotEmpty) ...[
                      _filterChip(
                        l.discFilterAll(turns.length),
                        turnFilter.isEmpty,
                        () => setState(() => turnFilter = ''),
                      ),
                      if (attentionCount > 0 || turnFilter == 'attention') ...[
                        const SizedBox(width: 6),
                        _filterChip(
                          l.discFilterAttention(attentionCount),
                          turnFilter == 'attention',
                          () => setState(() => turnFilter = 'attention'),
                        ),
                      ],
                      if (starredCount > 0 || turnFilter == 'starred') ...[
                        const SizedBox(width: 6),
                        _filterChip(
                          l.discFilterStarred(starredCount),
                          turnFilter == 'starred',
                          () => setState(() => turnFilter = 'starred'),
                        ),
                      ],
                    ],
                    if (currentBotId.isNotEmpty) ...[
                      if (turns.isNotEmpty || turnFilter.isNotEmpty)
                        const SizedBox(width: 6),
                      _filterChip(
                        l.discTabMemory,
                        false,
                        () => unawaited(details(initialTab: 'memory')),
                      ),
                    ],
                    if (turns.isNotEmpty) ...[
                      const SizedBox(width: 6),
                      _filterChip(
                        l.discTabTurns,
                        false,
                        () => unawaited(details(initialTab: 'turns')),
                      ),
                    ],
                  ],
                ),
              ),
            // 搜索时消息列表留在树里（IndexedStack），取消搜索回到原来的位置
            Expanded(
              child: IndexedStack(
                index: searching ? 1 : 0,
                sizing: StackFit.expand,
                children: [
                  Stack(
                    children: [
                      if (items.isEmpty)
                        GestureDetector(
                          behavior: HitTestBehavior.translucent,
                          onVerticalDragStart: (_) =>
                              FocusManager.instance.primaryFocus?.unfocus(),
                          child: state.loading
                              ? const Center(child: HexSpinner(size: Ic.hero))
                              : (turnFilter.isEmpty &&
                                    state.messages.isEmpty &&
                                    isDirectBotChat &&
                                    singleDirectBot != null)
                              ? Center(
                                  child: Column(
                                    mainAxisSize: MainAxisSize.min,
                                    children: [
                                      AgentTile(
                                        agent: discText(
                                          singleDirectBot!,
                                          'agent',
                                        ),
                                        size: Ic.hero,
                                      ),
                                      const SizedBox(height: 12),
                                      Text(
                                        discText(singleDirectBot!, 'name'),
                                        style: TextStyle(
                                          fontSize: Fs.title,
                                          fontWeight: Fw.bold,
                                          color: c.text,
                                        ),
                                      ),
                                    ],
                                  ),
                                )
                              : EmptyState(
                                  icon: Reicons.forum,
                                  text: turnFilter.isNotEmpty &&
                                          state.messages.isNotEmpty
                                      ? l.discFilterEmpty
                                      : l.discNoMessages,
                                ),
                        )
                      else
                        // 消息高度在图片、Markdown 排好后才定下来，不滚动时也要重算是否在底部；
                        // 任意触摸或用户主动滚动立即递增 _scrollGen，打断在途自动滚底避免抢手。
                        Listener(
                          behavior: HitTestBehavior.translucent,
                          onPointerDown: (_) {
                            _pointerDown = true;
                            _scrollGen++;
                          },
                          onPointerUp: (_) => _pointerDown = false,
                          onPointerCancel: (_) => _pointerDown = false,
                          child: NotificationListener<ScrollNotification>(
                            onNotification: (n) {
                              if (n is ScrollStartNotification &&
                                  n.dragDetails != null) {
                                _userDragging = true;
                                _scrollGen++;
                              } else if (n is ScrollEndNotification) {
                                _userDragging = false;
                                _sawUserScroll = false;
                              } else if (n is UserScrollNotification &&
                                  n.direction != ScrollDirection.idle) {
                                _sawUserScroll = true;
                                _scrollGen++;
                              } else if (n is OverscrollNotification &&
                                  n.dragDetails != null &&
                                  n.overscroll > 0 &&
                                  state.more &&
                                  !state.loading) {
                                // Android 等非回弹滚动下，内容不足一屏或顶到头继续下拉时触发补拉更早页。
                                _autoBackfillPages = 0;
                                unawaited(earlier());
                              }
                              return false;
                            },
                            child: NotificationListener<ScrollMetricsNotification>(
                              onNotification: (_) {
                                scrolled();
                                return false;
                              },
                              child: Builder(
                                // 取 SideSafe 之后的 context，避免把已消费的 top/left/right 安全区重新注回滚动条
                                builder: (innerContext) => MediaQuery.removePadding(
                                  context: innerContext,
                                  removeBottom: true,
                                  child: ListViewObserver(
                                    controller: observer,
                                    child: Builder(
                                      builder: (_) {
                                        final rowIndex = <String, int>{
                                          for (var i = 0; i < items.length; i++)
                                            items[items.length - 1 - i].key: i,
                                        };
                                        return ListView.builder(
                                          controller: scroll,
                                          reverse: true,
                                          keyboardDismissBehavior:
                                              ScrollViewKeyboardDismissBehavior
                                                  .onDrag,
                                          physics: _listPhysics(innerContext),
                                          padding: const EdgeInsets.symmetric(
                                            vertical: 8,
                                          ),
                                          itemCount: items.length,
                                          findChildIndexCallback: (key) =>
                                              key is ValueKey<String>
                                              ? rowIndex[key.value]
                                              : null,
                                          itemBuilder: (_, i) {
                                            final it =
                                                items[items.length - 1 - i];
                                            return KeyedSubtree(
                                              key: ValueKey(it.key),
                                              child: switch (it.kind) {
                                                DiscFeedItemKind.older =>
                                                  EarlierRow(
                                                    loading: state.loading,
                                                    failed: _earlierFailed,
                                                    onLoad: () => unawaited(
                                                      earlier(manual: true),
                                                    ),
                                                  ),
                                                DiscFeedItemKind.newer =>
                                                  SizedBox(
                                                    height: 44,
                                                    child: Center(
                                                      child: state.loading
                                                          ? const HexSpinner(
                                                              size: Ic.medium,
                                                            )
                                                          : TextButton(
                                                              onPressed: () =>
                                                                  unawaited(
                                                                    newer(
                                                                      manual:
                                                                          true,
                                                                    ),
                                                                  ),
                                                              child: Text(
                                                                _newerFailed
                                                                    ? l.commonRetry
                                                                    : l.discLater,
                                                              ),
                                                            ),
                                                    ),
                                                  ),
                                                DiscFeedItemKind.turnDivider =>
                                                  turnDividerRow(it.turn!),
                                                DiscFeedItemKind.chatterGroup =>
                                                  chatterGroupRow(it),
                                                DiscFeedItemKind.silentGroup =>
                                                  silentGroupRow(it),
                                                DiscFeedItemKind.execLeft =>
                                                  agentExecRow(
                                                    it.msg!,
                                                    it.execs,
                                                  ),
                                                DiscFeedItemKind.message =>
                                                  message(
                                                    it.msg!,
                                                    syntheticQuote:
                                                        it.syntheticQuote,
                                                    supersededDrafts:
                                                        it.supersededDrafts,
                                                  ),
                                              },
                                            );
                                          },
                                        );
                                      },
                                    ),
                                  ),
                                ),
                              ),
                            ),
                          ),
                        ),
                      if (showJumpBottom)
                        Positioned(
                          right: 16,
                          bottom: 12,
                          child: Material(
                            color: c.raised,
                            shape: const CircleBorder(),
                            elevation: 2,
                            shadowColor: c.shadow,
                            child: IconButton(
                              tooltip: l.discLatest,
                              onPressed: state.moreAfter ? latest : bottom,
                              icon: ReiconView(
                                Reicons.arrowDown,
                                size: Ic.medium,
                                color: c.muted,
                              ),
                            ),
                          ),
                        ),
                      if (uploading)
                        Positioned(
                          left: 0,
                          right: 0,
                          bottom: 12,
                          child: UploadBar(
                            index: uploadIndex,
                            count: uploadCount,
                            done: progress,
                            files: true,
                          ),
                        ),
                    ],
                  ),
                  searchResults(),
                ],
              ),
            ),
            if (!searching) ...[
              ChatDockContainer(
                maxHeight: dockMaxHeight,
                children: dockStackWidgets(),
              ),
              composer(),
            ],
              ],
            );
          },
        ),
      ),
    );
  }
}

/// 独立持有附言输入框控制器，确保在弹窗退场动画完成后才释放。
class _MultiNoteDialog extends StatefulWidget {
  const _MultiNoteDialog({
    required this.initial,
    required this.title,
    required this.hint,
    required this.cancelLabel,
    required this.saveLabel,
  });

  final String initial;
  final String title;
  final String hint;
  final String cancelLabel;
  final String saveLabel;

  @override
  State<_MultiNoteDialog> createState() => _MultiNoteDialogState();
}

class _MultiNoteDialogState extends State<_MultiNoteDialog> {
  late final TextEditingController ctl = TextEditingController(
    text: widget.initial,
  );

  @override
  void dispose() {
    ctl.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: Text(widget.title),
    content: TextField(
      controller: ctl,
      autofocus: true,
      maxLines: 4,
      minLines: 2,
      decoration: InputDecoration(hintText: widget.hint),
    ),
    actions: [
      TextButton(
        onPressed: () => Navigator.pop(context),
        child: Text(widget.cancelLabel),
      ),
      FilledButton(
        onPressed: () => Navigator.pop(context, ctl.text),
        child: Text(widget.saveLabel),
      ),
    ],
  );
}

/// 按与 Go 端 store.FormatMultiAnswer 一致的规则拼接多选勾选项与可选附言。
String formatMultiAnswer(
  List<String> choices,
  Set<int> selected,
  String note,
) {
  final trimmed = note.trim();
  final picked = <String>[
    for (var i = 0; i < choices.length; i++)
      if (selected.contains(i)) choices[i],
  ];
  if (picked.isEmpty) return trimmed;
  if (picked.length == 1 && trimmed.isEmpty) return picked.first;
  final body = picked.map((c) => '- $c').join('\n');
  if (trimmed.isEmpty) return body;
  return '$body\n\n$trimmed';
}
