import 'dart:async';
import 'dart:convert';
import 'dart:math' as math;

import 'package:flterm/flterm.dart' hide Key, TerminalScreen;
import 'package:flterm/flterm.dart' as flterm show TerminalScreen;
// ignore: implementation_imports
import 'package:flterm/src/foundation.dart' show CellMetrics;
// ignore: implementation_imports
import 'package:flterm/src/rendering.dart' show measureCellMetrics;
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:url_launcher/url_launcher.dart';

import '../app_state.dart';
import '../chat/chat.dart';
import '../chat/clipboard_paste.dart';
import '../chat/composer_attachments.dart';
import '../chat/image_pick.dart';
import '../chat/image_upload.dart';
import '../chat/send.dart';
import '../files/files.dart';
import '../l10n/l10n.dart';
import '../workspace/session_actions.dart';
import '../protocol/rpc.dart';
import '../settings/custom_keys.dart';
import '../ui/loading.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../workspace/models.dart';
import 'desk_fit.dart';
import 'selection_chrome.dart';
import 'frames.dart';
import 'keyboard_lift.dart';
import 'link_target.dart';
import 'quick_commands_sheet.dart';
import '../snippets/snippets_model.dart';
import '../snippets/snippets_sheet.dart';
import 'term_colors.dart';
import 'terminal_draft_bar.dart';
import 'terminal_scrollbar.dart';
import '../chat/media.dart';
import '../chat/tools.dart';
import '../desk/desk_page.dart';
import '../desk/plugin.dart' show deskSupported;
import '../voice/voice_bar.dart';
import '../voice/voice_config.dart';
import '../voice/voice_controller.dart';
import '../ui/reicon.dart';
import 'terminal_ghost_handle.dart';
import 'terminal_micro_ux.dart';

/// 完全复位（RIS）并清掉回滚。
final _resetBytes = Uint8List.fromList('\x1bc\x1b[3J'.codeUnits);

/// 终端视图。单测不要 import 这个文件：flterm 带原生库，宿主 VM 测试不该编它。
class TerminalScreen extends StatefulWidget {
  const TerminalScreen({
    super.key,
    required this.model,
    required this.tab,
    this.onOpenChat,
  });

  final PosseAppModel model;
  final SessionTab tab;

  /// 设置里选了先开终端时，从这里切到对话页。
  final ValueChanged<SessionTab>? onOpenChat;

  @override
  State<TerminalScreen> createState() => _TerminalScreenState();
}

class _TerminalScreenState extends State<TerminalScreen>
    with WidgetsBindingObserver {
  final _asm = TermAssembler();
  late final TerminalController _controller;
  StreamSubscription<Uint8List>? _binary;
  RpcStream? _stream;
  PhoneRpc? _bound;
  // 收到 end 帧的同一连接上最多借一次刷新自动重订（承接电脑端快速重启），避免真正退出后反复重订。
  PhoneRpc? _endOnRpc;
  var _reattachAfterEnd = false;
  // 终端存活态以 terminal.subscribe 服务端流为准：收到 end 或订阅返回 not_found 时置为已结束。
  var _streamEnded = false;
  DateTime? _streamEndedAt;
  var _cols = 0;
  var _rows = 0;
  /// 本地 flterm 最近一次完成布局并同步 resize 后的格子尺寸。
  var _viewCols = 0;
  var _viewRows = 0;
  final _resizes = ResizeGate();
  var _heldCols = 0;
  var _heldRows = 0;

  /// 本地终端里已经写过远端的快照。之前是空白，盖一个加载动画。
  var _painted = false;

  /// 当前订阅是不是按电脑布局订的（没带手机尺寸），以及电脑那边的列数、行数。
  var _heldDesk = false;
  var _deskCols = 0;
  var _deskRows = 0;

  bool get _desk => widget.model.settings.deskLayout;

  /// 电脑布局的画面：平移、捏合中的临时倍数。静止时字号已经按吸定的倍数排过，这里的倍数是 1。
  final _deskKey = GlobalKey();

  /// 电脑布局和手机布局外面包的层级不同。没有固定的 key，换布局时会新建一个终端视图、
  /// 帧末再销毁旧的；旧视图销毁时把控制器解绑（滚动、焦点、输入法），新视图刚接上就被断开。
  final _viewKey = GlobalKey();
  final _scroll = TerminalScrollController();
  var _panX = 0.0;
  var _panY = 0.0;
  var _pinch = 1.0;

  /// 平移和捏合中只重画这一层，不重建整个终端页。选区的复制按钮和把手也听它。
  final _pose = ValueNotifier<int>(0);

  /// 终端画面里到第几行为止有内容，弹键盘时按它算往上挪多少。
  final _contentRows = ValueNotifier<int>(0);

  /// 终端当前稳定输入锚点行（AI Agent 工作态按内容底边不变量锁定，其余按稳态防抖光标行），
  /// 供防误弹键盘热区判定。
  var _cursorRow = 0;
  late final _cursorAnchor = TerminalCursorAnchorTracker(
    onAnchorRow: (row) {
      if (mounted) _cursorRow = row;
    },
  );

  /// 外部滚动/交互唤醒右侧「小幽灵」手柄。
  final _ghostWake = ValueNotifier<int>(0);

  late final Listenable _moving = Listenable.merge([_pose, _contentRows]);
  var _pinching = false;
  var _pinchScale0 = 1.0;
  Offset _focalContent = Offset.zero;
  var _applying = false;
  var _gen = 0;
  Future<void> _gate = Future<void>.value();
  var _userScrolling = false;
  var _deferredFresh = false;
  Timer? _deferredFreshTimer;
  String? _notice;

  /// 正在上传的进度（第几份、总共几份、当前 0 到 1）；没在传时为空。
  (int, int, double)? _upload;
  // 正在传的是文件（快捷键栏的发送文件）还是图片（剪贴板）
  var _uploadFile = false;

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

  final _focus = FocusNode();
  final _draftController = TextEditingController();
  final _draftAttachments = <ComposerAttachment>[];
  var _draftAttachmentSeq = 0;
  late final String _draftHostKey;
  var _lastSavedDraftText = '';

  int _nextDraftAttachmentRef({bool hasPending = false}) {
    if (_draftAttachments.isEmpty && !hasPending) _draftAttachmentSeq = 0;
    return ++_draftAttachmentSeq;
  }

  final _draftFocus = FocusNode();
  late final VoiceController _voice;
  var _draftOpen = false;
  var _wasDraftPinned = true;
  var _wasKeyBarPinned = false;
  var _preferDraftFocus = true;
  var _draftHeight = 0.0;
  var _draftSending = false;
  var _busy = false;
  var _manualKeyBarOpen = false;
  var _draftSwitchPending = false;

  bool get _draftPinned => widget.model.settings.terminalDraftOpenByDefault;
  bool get _keyBarPinned => widget.model.settings.terminalKeyBarOpenByDefault;
  bool get _draftVisible => _draftPinned || _draftOpen;

  void _wakeGhost() => _ghostWake.value++;

  bool _isAtBottom() {
    if (_controller.activeScreen == flterm.TerminalScreen.alternate ||
        !_scroll.hasClients) {
      return true;
    }
    final pos = _scroll.position;
    if (!pos.hasContentDimensions ||
        !pos.hasPixels ||
        !pos.maxScrollExtent.isFinite) {
      return true;
    }
    if (pos.maxScrollExtent <= 1.0) return true;
    final cellHeight = mounted
        ? _cellMetrics(widget.model.settings.terminalFontSize).cellHeight
        : 0.0;
    final bottomSlop = math.max(2.0, cellHeight);
    return (pos.maxScrollExtent - pos.pixels) <= bottomSlop;
  }

  /// 方案 2：在 PTY 焦点伴生快捷键栏点「✎」切回草稿栏，先挂载草稿框再交接焦点，不触发 TextInput.hide。
  void _switchToDraftFromKeyBar() {
    _preferDraftFocus = true;
    setState(() => _draftSwitchPending = true);
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      _draftFocus.requestFocus();
      if (_draftSwitchPending) {
        setState(() => _draftSwitchPending = false);
      }
    });
  }

  void _switchToSession(SessionTab target) {
    if (!mounted || target.terminalId == widget.tab.terminalId) return;
    _dismissKeyboard();
    Navigator.of(context).pushReplacement(
      MaterialPageRoute<void>(
        builder: (_) => TerminalScreen(
          model: widget.model,
          tab: target,
          onOpenChat: widget.onOpenChat,
        ),
      ),
    );
  }

  /// 收起系统键盘：同时清焦点、同步 flterm 状态并直接发 TextInput.hide。
  /// flterm 或草稿框在连接被平台关闭/切焦点竞态后，单靠 unfocus() 不会向平台发 hide，必须显式兜底。
  void _dismissKeyboard() {
    final termFocused = _focus.hasFocus;
    _focus.unfocus();
    _draftFocus.unfocus();
    FocusManager.instance.primaryFocus?.unfocus();
    // _focus 原本有焦点时，unfocus() 会在微任务里把 _keyboardState 切到 hidden 并关连接；
    // 此时不能抢先调 hideKeyboard()，否则 hasFocus 仍为 true 会触发 ensureAttached 重开连接。
    if (!termFocused) _controller.hideKeyboard();
    unawaited(SystemChannels.textInput.invokeMethod<void>('TextInput.hide'));
  }

  /// 仅在键盘打开或终端/草稿框持有焦点时收起键盘，避免无关滚动重复触发平台调用。
  void _dismissKeyboardOnScroll() {
    if (MediaQuery.viewInsetsOf(context).bottom <= 0 &&
        !_focus.hasFocus &&
        !_draftFocus.hasFocus) {
      return;
    }
    _dismissKeyboard();
  }

  void _syncPreferredFocus() {
    if (_focus.hasFocus) {
      _preferDraftFocus = false;
      if (!_keyBarPinned) _manualKeyBarOpen = false;
    } else if (_draftFocus.hasFocus) {
      _preferDraftFocus = true;
    }
    if (mounted) setState(() {});
  }

  /// 点快捷键栏的键盘键走这里：键盘弹着就放下，收着就弹出来。
  void _toggleKeyboard() {
    if (MediaQuery.viewInsetsOf(context).bottom > 0) {
      _dismissKeyboard();
      return;
    }
    if (_draftVisible && _preferDraftFocus) {
      final hadFocus = _draftFocus.hasFocus;
      _draftFocus.requestFocus();
      // 新获焦交由 EditableText 自己 attach 并弹键盘，避免在 attach 前抢发裸 TextInput.show；
      // 焦点本就在草稿框但键盘被系统收起时，requestFocus 不触发重连，才补发 TextInput.show。
      if (hadFocus) {
        unawaited(
          SystemChannels.textInput.invokeMethod<void>('TextInput.show'),
        );
      }
      return;
    }
    _showKeyboard();
  }

  /// 点终端只弹键盘、不收：输入框就在终端里，焦点已在终端且键盘弹着时点一下多半是在挪光标、点选项。
  /// 若当前焦点在草稿框等其他输入控件，即使键盘已弹起也直接切给终端；
  /// 同微任务交接焦点不会触发 TextInput.hide，软键盘保持不落不闪。
  void _showKeyboard() {
    if (_focus.hasFocus) {
      if (MediaQuery.viewInsetsOf(context).bottom > 0) return;
      // 焦点仍在终端但键盘被系统收起（或连接已被平台关闭）时，重建 flterm 输入连接并拉起输入法。
      if (_controller.keyboardState == KeyboardState.showing) {
        _controller.hideKeyboard();
      }
      _controller.showKeyboard();
      unawaited(SystemChannels.textInput.invokeMethod<void>('TextInput.show'));
      return;
    }
    _focus.requestFocus();
  }

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _controller = TerminalController()
      ..onOutput = _onOutput
      ..onScrollOutput = _onScrollOutput
      ..onResize = _onResize;
    _scroll.addListener(_onScrollPositionChanged);
    _wasDraftPinned = _draftPinned;
    _wasKeyBarPinned = _keyBarPinned;
    _manualKeyBarOpen = _keyBarPinned;
    _draftOpen = _draftPinned;
    _preferDraftFocus = _draftPinned;
    _draftHostKey = widget.model.draftHostKey;
    _restoreDraft();
    _draftController.addListener(_onDraftTextChanged);
    _agentState = agentStateOf(_liveTab.state);
    _syncCursorAnchorMode(_liveTab, _agentState!);
    _focus.addListener(_syncPreferredFocus);
    _draftFocus.addListener(_syncPreferredFocus);
    _voice = VoiceController(
      readConfig: () => VoiceConfig.fromSettings(widget.model.settings),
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
  }

  List<String> _voiceContextTerms() {
    final terms = <String>[];
    final tab = _liveTab;
    if (tab.agent case final a? when a.isNotEmpty) terms.add(a);
    for (final wt in widget.model.worktrees) {
      if (wt.id == widget.tab.worktreeId) {
        if (wt.repo.isNotEmpty) terms.add(wt.repo);
        if (wt.branch.isNotEmpty) terms.add(wt.branch);
        if (wt.name.isNotEmpty) terms.add(wt.name);
        break;
      }
    }
    return terms;
  }

  void _restoreDraft() {
    final saved = widget.model.sessionDrafts.read(
      _draftHostKey,
      widget.tab.terminalId,
    );
    if (saved == null || !saved.hasTerminalContent) return;
    final uploaded = saved.uploadedAttachments;
    if (saved.text.isNotEmpty) {
      _draftController.value = TextEditingValue(
        text: saved.text,
        selection: TextSelection.collapsed(offset: saved.text.length),
      );
      _lastSavedDraftText = saved.text;
    }
    if (uploaded.isNotEmpty) {
      _draftAttachments.addAll(uploaded);
    }
    _draftAttachmentSeq = saved.attachmentSeq;
    for (final a in _draftAttachments) {
      final ref = a.refNumber ?? 0;
      if (ref > _draftAttachmentSeq) _draftAttachmentSeq = ref;
    }
    // 折叠模式下若恢复出未发送草稿，自动展开草稿栏方便直接看到内容，不抢焦点弹键盘。
    if (!_draftPinned) _draftOpen = true;
  }

  /// 只读同步草稿文字到共享草稿仓库，绝不回写 controller 以免干扰输入法组合态。
  void _onDraftTextChanged() {
    final text = _draftController.text;
    if (text == _lastSavedDraftText) return;
    _lastSavedDraftText = text;
    _persistDraft();
  }

  void _persistDraft({bool flush = false}) {
    _lastSavedDraftText = _draftController.text;
    widget.model.sessionDrafts.save(
      hostKey: _draftHostKey,
      terminalId: widget.tab.terminalId,
      text: _draftController.text,
      attachments: _draftAttachments,
      attachmentSeq: _draftAttachmentSeq,
      preservePendingUploads: true,
    );
    if (flush) {
      unawaited(widget.model.sessionDrafts.flush());
    }
  }

  void _onVoiceResult(String text) {
    if (!mounted) return;
    if (!_draftOpen) {
      setState(() => _draftOpen = true);
    }
    // 只插入、不抢焦点：录音时输入框被换下、键盘已收起，转写完再弹出来会把终端顶上去又落回，挡住发送
    _insertVoiceIntoDraft(text);
  }

  void _insertVoiceIntoDraft(String incoming) {
    final sel = _draftController.selection;
    final merged = mergeVoiceDraft(
      current: _draftController.text,
      start: sel.isValid ? sel.start : _draftController.text.length,
      end: sel.isValid ? sel.end : _draftController.text.length,
      incoming: incoming,
    );
    _draftController.value = TextEditingValue(
      text: merged.text,
      selection: TextSelection.collapsed(offset: merged.cursor),
    );
  }

  void _insertRawIntoDraft(String raw) {
    final sel = _draftController.selection;
    final merged = insertRawDraft(
      current: _draftController.text,
      start: sel.isValid ? sel.start : _draftController.text.length,
      end: sel.isValid ? sel.end : _draftController.text.length,
      raw: raw,
    );
    _draftController.value = TextEditingValue(
      text: merged.text,
      selection: TextSelection.collapsed(offset: merged.cursor),
    );
  }

  void _insertPathIntoDraft(String path) {
    final sel = _draftController.selection;
    final merged = insertPathDraft(
      current: _draftController.text,
      start: sel.isValid ? sel.start : _draftController.text.length,
      end: sel.isValid ? sel.end : _draftController.text.length,
      path: path,
    );
    _draftController.value = TextEditingValue(
      text: merged.text,
      selection: TextSelection.collapsed(offset: merged.cursor),
    );
  }

  /// 把终端选区文字填入底部草稿输入框：草稿栏收起时自动展开，并聚焦输入框方便继续编辑或发送。
  void _insertSelectionToDraft(String text) {
    if (!mounted || text.isEmpty) return;
    if (!_draftVisible) {
      setState(() => _draftOpen = true);
    }
    _insertRawIntoDraft(text);
    _focus.unfocus();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _draftVisible) _draftFocus.requestFocus();
    });
  }

  void _onVoiceKey() {
    switch (draftKeyAction(draftOpen: _draftOpen, stage: _voice.stage)) {
      case DraftKeyAction.open:
        _focus.unfocus();
        setState(() => _draftOpen = true);
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (mounted && _draftOpen) _draftFocus.requestFocus();
        });
      case DraftKeyAction.finish:
        unawaited(_voice.finish());
      case DraftKeyAction.ignore:
        break;
      case DraftKeyAction.collapse:
        _collapseDraft();
    }
  }

  void _collapseDraft() {
    if (_voice.isBusy) unawaited(_voice.cancel());
    _draftFocus.unfocus();
    setState(() {
      _draftOpen = false;
      _draftHeight = 0;
    });
  }

  /// 仅填入不回车：仅允许安全单行纯文本（防本地括号粘贴状态落后导致多行被执行），并等 RPC 回执确认后再清理已提交的草稿快照。
  Future<void> _pasteDraftToTerminal() async {
    final rpc = widget.model.rpc;
    final textSnapshot = _draftController.text;
    final attSnapshot = List<ComposerAttachment>.from(_draftAttachments);
    if (rpc == null ||
        (textSnapshot.trim().isEmpty && attSnapshot.isEmpty) ||
        _draftSending) {
      return;
    }
    if (textSnapshot.isNotEmpty &&
        encodeSafeTerminalPaste(textSnapshot) == null) {
      _flash(context.l10n.terminalDraftPasteUnsafe);
      return;
    }
    final composed = composeTerminalDraftText(
      textSnapshot,
      attSnapshot,
      singleLine: true,
    );
    final bytes = encodeSafeTerminalPaste(composed);
    if (bytes == null) {
      _flash(context.l10n.terminalDraftPasteUnsafe);
      return;
    }
    setState(() => _draftSending = true);
    try {
      final outcome = await sendTerminal(
        rpc,
        terminal: widget.tab.terminalId,
        raw: bytes,
        enter: false,
      );
      if (!mounted) return;
      final note = sendOutcomeText(context.l10n, outcome);
      if (note.isNotEmpty) {
        _flash(note);
        return;
      }
      // 仅清理本次提交对应的文本快照和附件，避免抹掉等待回执期间新编辑的草稿。
      final textMatches = _draftController.text == textSnapshot;
      if (textMatches) _draftController.clear();
      setState(() {
        _draftAttachments.removeWhere(attSnapshot.contains);
        if (textMatches &&
            _draftAttachments.isEmpty &&
            !widget.model.settings.terminalDraftOpenByDefault) {
          _draftOpen = false;
          _draftHeight = 0;
        }
      });
      _persistDraft();
      if (textMatches && _draftAttachments.isEmpty) {
        _draftFocus.unfocus();
        _focus.requestFocus();
      }
    } finally {
      if (mounted) setState(() => _draftSending = false);
    }
  }

  Future<void> _sendDraftToTerminal() async {
    final rpc = widget.model.rpc;
    final textSnapshot = _draftController.text;
    final attSnapshot = List<ComposerAttachment>.from(_draftAttachments);
    if (rpc == null ||
        (textSnapshot.trim().isEmpty && attSnapshot.isEmpty) ||
        _draftSending) {
      return;
    }
    List<List<int>>? keys;
    if (_liveTab.agent == 'antigravity' && attSnapshot.isNotEmpty) {
      final paths = [
        for (final a in attSnapshot)
          if (a.remotePath case final p? when p.isNotEmpty) p,
      ];
      keys = antigravityImageKeys(
        textSnapshot,
        paths,
        imageOnlyCaption: attSnapshot.every((a) => a.isImage)
            ? context.l10n.chatImageCount(attSnapshot.length)
            : context.l10n.composerAttachmentCount(attSnapshot.length),
      );
    }
    final composed = composeTerminalDraftText(
      textSnapshot,
      attSnapshot,
      singleLine: false,
    );
    setState(() => _draftSending = true);
    try {
      final outcome = await sendTerminal(
        rpc,
        terminal: widget.tab.terminalId,
        text: keys == null ? composed : '',
        keys: keys,
        enter: true,
      );
      if (!mounted) return;
      final note = sendOutcomeText(context.l10n, outcome);
      if (note.isNotEmpty) {
        _flash(note);
        return;
      }
      final textMatches = _draftController.text == textSnapshot;
      if (textMatches) _draftController.clear();
      setState(() {
        _draftAttachments.removeWhere(attSnapshot.contains);
        if (textMatches &&
            _draftAttachments.isEmpty &&
            !widget.model.settings.terminalDraftOpenByDefault) {
          _draftFocus.unfocus();
          _draftOpen = false;
          _draftHeight = 0;
        }
      });
      _persistDraft();
    } finally {
      if (mounted) setState(() => _draftSending = false);
    }
  }

  Future<void> _onTapDraftAttachment(int index) async {
    if (index < 0 || index >= _draftAttachments.length || _draftSending) return;
    final item = _draftAttachments[index];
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
    if (_ended || _draftSending) return;
    final liveIndex = _draftAttachments.indexOf(item);
    if (liveIndex < 0) return;
    switch (action) {
      case ComposerAttachmentAction.insertRef:
        _insertPathIntoDraft('#${item.resolvedRef(liveIndex)}');
      case ComposerAttachmentAction.insertPath:
        final path = item.remotePath;
        if (path == null || path.isEmpty) return;
        setState(() => _draftAttachments.removeAt(liveIndex));
        _insertPathIntoDraft(shellPath(path));
        _persistDraft();
      case ComposerAttachmentAction.remove:
        setState(() => _draftAttachments.removeAt(liveIndex));
        _persistDraft();
      case ComposerAttachmentAction.copyPath:
        break;
    }
  }

  Animation<double>? _entry;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final entry = ModalRoute.of(context)?.animation;
    if (entry == _entry) return;
    _entry?.removeStatusListener(_onEntry);
    _entry = entry?..addStatusListener(_onEntry);
  }

  /// 推入动画（连同从对话页过来时键盘收起）途中尺寸会连着变几次，停稳后再按电脑上的画面重来一遍。
  /// 第一份快照还没到时不用：本地是空的，没什么可错位，正在路上的快照就是按现在的尺寸订的，
  /// 重订会把它丢掉，空白多等一个来回。
  void _onEntry(AnimationStatus status) {
    if (status == AnimationStatus.completed && _painted) _schedule(fresh: true);
  }

  @override
  void dispose() {
    _resizeTimer?.cancel();
    _deferredFreshTimer?.cancel();
    _entry?.removeStatusListener(_onEntry);
    _noticeTimer?.cancel();
    _gen++;
    WidgetsBinding.instance.removeObserver(this);
    widget.model.removeListener(_onModel);
    _scroll.removeListener(_onScrollPositionChanged);
    unawaited(_detach());
    _controller.dispose();
    _scroll.dispose();
    _pose.dispose();
    _contentRows.dispose();
    _cursorAnchor.dispose();
    _ghostWake.dispose();
    _focus.removeListener(_syncPreferredFocus);
    _draftFocus.removeListener(_syncPreferredFocus);
    _draftController.removeListener(_onDraftTextChanged);
    _persistDraft(flush: true);
    _focus.dispose();
    _draftController.dispose();
    _draftFocus.dispose();
    _voice.dispose();
    super.dispose();
  }

  /// 切到过后台（hidden、paused）。下拉控制中心、来电横幅只到 inactive，回来时不算。
  var _wentAway = false;
  int? _termEpoch;
  int? _lastSeq;
  var _dirty = false;
  var _forceFullSnapshot = false;

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    switch (state) {
      case AppLifecycleState.hidden:
      case AppLifecycleState.paused:
        _wentAway = true;
        _clearPendingPieces(markDirtyIfDropped: true);
      case AppLifecycleState.resumed:
        // 仅在后台期间丢过暂存/出现序号缺口、流已断、RPC 换过或尺寸变脏时才重订；
        // 连接一直健康且未丢字时零重订、不复位画面与回滚区。
        if (_wentAway) {
          _wentAway = false;
          final needResync =
              _dirty ||
              _stream == null ||
              !identical(widget.model.rpc, _bound) ||
              _resizes.isDirty;
          if (needResync) {
            _schedule(fresh: _forceFullSnapshot || _resizes.isDirty);
          }
        }
      case AppLifecycleState.inactive:
      case AppLifecycleState.detached:
        break;
    }
  }

  String _titleKey = '';
  AgentState? _agentState;

  void _onModel() {
    // 断线重连换到新 RPC 连接时，放行重新探测一次远端存活态。
    if (_streamEnded &&
        widget.model.rpc != null &&
        _endOnRpc != null &&
        !identical(_endOnRpc, widget.model.rpc)) {
      _streamEnded = false;
      _streamEndedAt = null;
      _endOnRpc = null;
      _reattachAfterEnd = false;
    }
    // 电脑端快速重启同一终端时，若 end 之后的新一轮全量刷新确认该终端仍在运行，
    // 在同连接上最多放行一次自动重订；已关闭、休眠或真正退出的终端不会满足此条件。
    if (_streamEnded &&
        _reattachAfterEnd &&
        widget.model.rpc != null &&
        identical(_endOnRpc, widget.model.rpc) &&
        !widget.model.isRestarting(widget.tab.terminalId)) {
      final refreshedAt = widget.model.lastWorktreesRefreshedAt;
      final endedAt = _streamEndedAt;
      final current = _modelTab;
      final liveAgent =
          current != null &&
          !current.parked &&
          current.posse != 'lost' &&
          ((current.state?.isNotEmpty ?? false) ||
              (current.posse?.isNotEmpty ?? false));
      if (liveAgent &&
          refreshedAt != null &&
          endedAt != null &&
          refreshedAt.isAfter(endedAt)) {
        _streamEnded = false;
        _streamEndedAt = null;
        _reattachAfterEnd = false;
        _schedule(fresh: true);
      }
    }
    final ended = _ended;
    if (ended) {
      _resizeTimer?.cancel();
      if (_stream != null) unawaited(_detach());
    } else if (widget.model.rpc != _bound) {
      final rpc = widget.model.rpc;
      if (_endOnRpc == null || !identical(_endOnRpc, rpc)) {
        _endOnRpc = null;
        _reattachAfterEnd = false;
        _schedule();
      } else if (_reattachAfterEnd &&
          !widget.model.isRestarting(widget.tab.terminalId)) {
        _reattachAfterEnd = false;
        _schedule(fresh: true);
      }
    }
    // 标题或状态变了才重建，轮询没变化时不动终端视图
    final tab = _liveTab;
    // agent 停下来（一轮做完、等人）时按电脑上的画面重来一遍：手机上偶尔会和电脑对不上，
    // agent 只重画变了的格子，错位的地方不会自己好；停下时重取，不打断它干活时的输出。
    final agentState = agentStateOf(tab.state);
    if (!ended && agentState == AgentState.working) {
      _deferredFresh = false;
      _deferredFreshTimer?.cancel();
    } else if (!ended &&
        _agentState == AgentState.working &&
        agentState != AgentState.working) {
      if (_shouldDeferFresh()) {
        _deferredFresh = true;
      } else {
        _deferredFresh = false;
        _schedule(fresh: true);
      }
    } else if (!ended &&
        _deferredFresh &&
        !_userScrolling &&
        !_shouldDeferFresh()) {
      // 渲染层 correctBy 吸底时不发 scroll 通知，轮询回调时兜底触发补刷。
      _armDeferredFreshFlush();
    }
    _agentState = agentState;
    _syncCursorAnchorMode(tab, agentState);
    final pinned = _draftPinned;
    final keyBarPinned = _keyBarPinned;
    if (pinned != _wasDraftPinned) {
      _wasDraftPinned = pinned;
      if (pinned) {
        _draftOpen = true;
        _manualKeyBarOpen = keyBarPinned;
        // 正在终端打字时不抢走下一次键盘恢复目标。
        if (!_focus.hasFocus) _preferDraftFocus = true;
      } else if (_draftController.text.isEmpty &&
          _draftAttachments.isEmpty &&
          !_voice.isBusy &&
          !_voice.hasFailedRetry) {
        _draftOpen = false;
        _draftHeight = 0;
      }
    }
    if (keyBarPinned != _wasKeyBarPinned) {
      _wasKeyBarPinned = keyBarPinned;
      _manualKeyBarOpen = keyBarPinned;
    }
    final key =
        '${tab.title}|${tab.agent}|${tab.sessionId}|${tab.state}|${tab.posse}|${tab.toolName}|${tab.pinned}|${tab.parked}|${tab.lark}|${widget.model.settings.terminalFontSize}|$pinned|$keyBarPinned|$ended|${widget.model.rpc == null}';
    if (key != _titleKey && mounted) setState(() => _titleKey = key);
  }

  /// 尺寸停止变化多久才重新订阅。
  static const _resizeSettle = Duration(milliseconds: 150);
  Timer? _resizeTimer;

  void _onResize(int cols, int rows) {
    _viewCols = cols;
    _viewRows = rows;
    // 电脑布局把控件排成桌面的格子，这里报上来的是电脑的列数。记成手机视口的话，
    // 关掉电脑布局会按桌面宽度去 HoldSize。
    if (_desk) return;
    // 推入页面、转屏、从后台回来重新布局时一次会连着报好几个尺寸。每个都订阅的话，电脑上的终端
    // 跟着连改几次尺寸，agent 每次都重画，手机也连着复位、写快照几次。等尺寸稳定下来只订阅一次；
    // 途中收到的旧尺寸输出会画乱本地画面，由这次的快照盖掉
    // 还没写过快照时本地是空的，裁不坏什么；尺寸和订阅时一样就不用重订
    if (_painted) _resizes.changed();
    _resizeTimer?.cancel();
    _resizeTimer = Timer(_resizeSettle, () {
      if (!mounted || _desk || !_resizes.report(cols, rows)) return;
      _cols = cols;
      _rows = rows;
      _cursorAnchor.invalidateLearnedOffset();
      _schedule(fresh: true);
    });
  }

  /// 电脑布局时 flterm 的 onResize 不能用，手机这块区域的列数从布局算，留给关掉时订阅。
  void _notePhoneBox(BoxConstraints box) {
    if (!_desk && _cols >= 20) return;
    final cell = _cellMetrics(widget.model.settings.terminalFontSize);
    if (cell.cellWidth <= 0 || cell.cellHeight <= 0) return;
    var cols = (box.maxWidth / cell.cellWidth).floor();
    if (_cropGrok) cols += _grokMargin * 2;
    final rows = (box.maxHeight / cell.cellHeight).floor();
    if (cols < 20 || rows < 8) return;
    if (cols == _cols && rows == _rows) return;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      if (!_desk && _cols >= 20) return;
      if (cols == _cols && rows == _rows) return;
      _cols = cols;
      _rows = rows;
      _resizes.set(cols, rows);
      _schedule();
    });
  }

  /// 每次量都要排两段文字，电脑布局一次构建要量好几次，按字号记下来。
  final _metricsCache = <(double, double), CellMetrics>{};

  CellMetrics _cellMetrics(double fontSize) {
    final dpr = MediaQuery.devicePixelRatioOf(context);
    if (_metricsCache.length > 32) _metricsCache.clear();
    return _metricsCache.putIfAbsent(
      (fontSize, dpr),
      () => measureCellMetrics(
        fontSize: fontSize,
        fontFamily: monoFamily,
        fontFamilyFallback: monoFallback,
        devicePixelRatio: dpr,
      ),
    );
  }

  /// [fresh] 时尺寸没变也重新订阅，拿一份新快照。
  void _schedule({bool fresh = false}) {
    if (_ended) return;
    // 尺寸还在变（推入动画、从后台回来时重新布局）：等它停下来那次订阅，现在按旧尺寸订一份只会多一次错位
    if (fresh && (_resizeTimer?.isActive ?? false)) return;
    _gate = _gate.then((_) => _open(fresh: fresh)).catchError((Object _) {});
  }

  Future<void> _open({bool fresh = false}) async {
    final rpc = widget.model.rpc;
    if (!mounted || rpc == null || _ended || _cols < 20 || _rows < 8) return;
    final desk = _desk;
    if (!fresh &&
        identical(rpc, _bound) &&
        _stream != null &&
        _heldDesk == desk &&
        (desk || (_cols == _heldCols && _rows == _heldRows))) {
      return;
    }
    if (fresh) {
      // 已经因回前台、resize 等原因触发了全量重订，清掉旧的推迟补刷避免重复拉快照。
      _deferredFresh = false;
      _deferredFreshTimer?.cancel();
    }
    final gen = ++_gen;
    _clearPendingPieces();
    final cols = _cols;
    final rows = _rows;
    final canTryResume =
        !fresh &&
        !_forceFullSnapshot &&
        !desk &&
        _termEpoch != null &&
        _termEpoch! > 0 &&
        _lastSeq != null &&
        !_resizes.isDirty &&
        _painted;
    // 先用新尺寸订阅并等新流 subscribed 帧落地，再退掉旧的。常驻进程的尺寸锁定是叠起来的：
    // 先退旧的会有一瞬间没有手机，终端退回桌面的宽度，agent 按桌面宽度重画一遍，屏幕就乱了。
    final oldRpc = _bound;
    final oldStream = _stream;
    final oldBinary = _binary;
    _asm.expect();
    if (!canTryResume) {
      _bullets = BulletFix();
    }
    _binary = rpc.binary.listen(
      (bytes) {
        if (!mounted || gen != _gen) return;
        final piece = _asm.add(bytes);
        if (piece != null) _applyPiece(piece);
      },
      onDone: () {
        if (gen != _gen) return;
        _dirty = true;
        _stream = null;
        _bound = null;
      },
    );
    await oldBinary?.cancel();
    final subscribedReady = Completer<void>();
    void signalSubscribed() {
      if (!subscribedReady.isCompleted) subscribedReady.complete();
    }
    try {
      // 电脑布局不带手机尺寸：常驻进程不改终端尺寸，电脑上照常
      final stream = await rpc.subscribe('terminal.subscribe', {
        'terminal': widget.tab.terminalId,
        if (!desk) 'viewport': {'cols': cols, 'rows': rows},
        if (canTryResume) 'resume': {'epoch': _termEpoch, 'seq': _lastSeq},
      });
      if (gen != _gen || !mounted) {
        await _drop(rpc, stream);
        return;
      }
      _bound = rpc;
      _stream = stream;
      _heldCols = cols;
      _heldRows = rows;
      _heldDesk = desk;
      stream.frames.listen(
        (frame) {
          if (!mounted || gen != _gen) return;
          final sid = frame['streamId'];
          final type = frame['type'];
          // 重新订阅时没带配色（换到了旧版常驻进程）就退回照手机主题画
          if (type == 'subscribed' || type == 'colors') {
            final colors = TermColors.parse(frame['colors']);
            if ((type == 'subscribed' || colors != null) && colors != _colors) {
              setState(() => _colors = colors);
            }
          }
          if (type == 'subscribed' || type == 'inlineImages') {
            final raw = frame['inlineImages'];
            final on = raw is bool ? raw : true;
            if (type == 'subscribed' || raw is bool) {
              final limit = on ? const TerminalConfig().kittyImageStorageLimit : 0;
              if (_controller.config.kittyImageStorageLimit != limit) {
                _controller.config = _controller.config.copyWith(
                  kittyImageStorageLimit: limit,
                );
              }
            }
          }
          if (type == 'subscribed' && sid is num) {
            final ep = frame['epoch'];
            if (ep is num && ep > 0) _termEpoch = ep.toInt();
            final resumed = frame['resumed'] == true;
            if (resumed) {
              _dirty = false;
              _forceFullSnapshot = false;
            } else {
              _bullets = BulletFix();
            }
            _endOnRpc = null;
            _reattachAfterEnd = false;
            _streamEndedAt = null;
            if (_streamEnded || _notice == context.l10n.terminalExited) {
              setState(() {
                _streamEnded = false;
                if (_notice == context.l10n.terminalExited) _notice = null;
              });
            }
            for (final piece in _asm.accept(sid.toInt())) {
              _applyPiece(piece);
            }
            signalSubscribed();
          }
          if (frame['type'] == 'end') {
            signalSubscribed();
            _stream = null;
            _bound = null;
            _endOnRpc = rpc;
            _reattachAfterEnd = true;
            if (!widget.model.isRestarting(widget.tab.terminalId)) {
              _resizeTimer?.cancel();
              _streamEndedAt = DateTime.now();
              setState(() {
                _streamEnded = true;
                _notice = context.l10n.terminalExited;
              });
            }
          }
        },
        onError: (Object error) {
          signalSubscribed();
          // 订阅被拒的错误回复在订阅返回之后才到，从这里来；断线由重连接手，不提示
          if (!mounted || gen != _gen) return;
          if (error is RpcException && error.code == 'closed') return;
          final gone = error is RpcException && error.code == 'not_found';
          if (gone) {
            _stream = null;
            _bound = null;
            _endOnRpc = rpc;
            _reattachAfterEnd = false;
            _streamEndedAt = null;
            _resizeTimer?.cancel();
            unawaited(_binary?.cancel());
            _binary = null;
          }
          setState(() {
            if (gone) _streamEnded = true;
            _notice = friendlyError(error, context.l10n);
          });
        },
        onDone: signalSubscribed,
      );
      // 跨连接换流时先等新流首个 subscribed 帧（上限 2s）再退订旧流，防旧退订抢先清掉 HoldSize 导致尺寸翻转。
      if (oldRpc != null && oldStream != null && !identical(oldRpc, rpc)) {
        try {
          await subscribedReady.future.timeout(const Duration(seconds: 2));
        } on Object {
          // 超时后照常释放旧流
        }
      }
    } catch (error) {
      signalSubscribed();
      if (gen != _gen || !mounted) return;
      await _binary?.cancel();
      _binary = null;
      final gone = error is RpcException && error.code == 'not_found';
      if (gone) {
        _endOnRpc = rpc;
        _reattachAfterEnd = false;
        _streamEndedAt = null;
        _resizeTimer?.cancel();
      }
      setState(() {
        if (gone) _streamEnded = true;
        _notice = friendlyError(error, context.l10n);
      });
    } finally {
      if (oldRpc != null && oldStream != null) {
        await _drop(oldRpc, oldStream);
      }
    }
  }

  Future<void> _detach() async {
    final rpc = _bound;
    final stream = _stream;
    _stream = null;
    _bound = null;
    _heldCols = 0;
    _heldRows = 0;
    _clearPendingPieces();
    await _binary?.cancel();
    _binary = null;
    if (rpc != null && stream != null) await _drop(rpc, stream);
  }

  Future<void> _drop(PhoneRpc rpc, RpcStream stream) async {
    unawaited(
      rpc
          .call('terminal.unsubscribe', {'requestId': stream.id})
          .catchError((Object _) => <String, Object?>{}),
    );
    await stream.cancel();
  }

  /// 快照和输出是远端画面。写进去时本地模拟器可能应答查询，那些字节不能再送回 PTY。
  Widget _terminalView(
    PosseColors c, {
    double? fontSize,
    ScrollPhysics? scrollPhysics,
    EdgeInsets backgroundBleed = EdgeInsets.zero,
  }) => TerminalView(
    key: _viewKey,
    controller: _controller,
    theme: terminalTheme(
      c,
      colors: _colors,
      fontSize: fontSize ?? widget.model.settings.terminalFontSize,
    ),
    // 进来先看画面，点一下终端才弹键盘，不然键盘挡住半屏
    autofocus: false,
    focusNode: _focus,
    padding: EdgeInsets.zero,
    backgroundBleed: backgroundBleed,
    // 不满一屏时也接受拖动，方便用户在短终端画面上滑动主动收起键盘
    scrollPhysics: scrollPhysics ?? const AlwaysScrollableScrollPhysics(),
    scrollController: _scroll,
    linkSettings: LinkSettings(onActivate: _onLink),
    onHyperlinkLongPress: (uri) => unawaited(_copyLink(uri)),
    onCopy: () => unawaited(copyTerminalSelection(context, _controller)),
    onContentRows: _onContentRows,
    onCursorRow: _onCursorRow,
    onTapCell: _onTapCell,
  );

  void _syncCursorAnchorMode(SessionTab tab, AgentState state) {
    _cursorAnchor.updateMode(
      agent: tab.agent,
      working: state == AgentState.working,
    );
  }

  void _onContentRows(int rows) {
    _contentRows.value = rows;
    _cursorAnchor.updateContentRows(rows);
  }

  void _onCursorRow(int row, bool cursorVisible) =>
      _cursorAnchor.updateCursor(row, cursorVisible: cursorVisible);

  /// 防误弹键盘：仅点在当前光标行热区内才弹起键盘；热区外若键盘已开则顺手收起，否则忽略。
  /// 热区行数在 [terminalTapHotzoneRadius] 基础上保底 40pt 物理触控半径，避免小字号或电脑缩放模式下拇指点不中提示行。
  /// 鼠标跟踪类 TUI（opencode/vim/lazygit 等）点热区外不收键盘；翻看回滚历史时点历史行不误弹键盘。
  void _onTapCell(Position cell) {
    _wakeGhost();
    final keyboardUp = MediaQuery.viewInsetsOf(context).bottom > 0;
    final mouseTracked = _controller.mouseTracking != MouseTracking.none;
    if (!_isAtBottom()) {
      if (keyboardUp && !mouseTracked) _dismissKeyboard();
      return;
    }
    final fontSize = _desk && _deskCols > 0
        ? _deskFont(_deskBox?.size.width ?? MediaQuery.sizeOf(context).width)
        : widget.model.settings.terminalFontSize;
    final cellHeight = _cellMetrics(fontSize).cellHeight * (_desk ? _pinch : 1);
    final radius = cellHeight > 0
        ? math.max(terminalTapHotzoneRadius, (40.0 / cellHeight).ceil())
        : terminalTapHotzoneRadius;
    switch (decideTerminalTap(
      tapRow: cell.row,
      anchorRow: _cursorRow,
      keyboardUp: keyboardUp,
      radius: radius,
      dismissOutsideWhenKeyboardUp: !mouseTracked,
    )) {
      case TerminalTapDecision.showKeyboard:
        _showKeyboard();
      case TerminalTapDecision.dismissKeyboard:
        _dismissKeyboard();
      case TerminalTapDecision.ignore:
        break;
    }
  }

  void _onTapDeskOutside() {
    _wakeGhost();
    if (MediaQuery.viewInsetsOf(context).bottom > 0) {
      _dismissKeyboard();
    }
  }

  Future<void> _copyLink(String uri) async {
    await Clipboard.setData(ClipboardData(text: uri));
    if (mounted) _flash(context.l10n.commonCopied);
  }

  /// 轻点终端里的链接：网址交给系统浏览器，工作区里的文件在文件页里看。
  void _onLink(ActivatedLink link) {
    final root = widget.model.worktrees
        .where((w) => w.id == widget.tab.worktreeId)
        .firstOrNull
        ?.path;
    final target = resolveLink(
      uri: link.uri,
      filePath: link.file?.path,
      resolvedPath: link.file?.resolvedPath,
      root: root,
    );
    switch (target) {
      case OpenUrl(:final uri):
        unawaited(_openUrl(uri));
      case OpenFile(:final path):
        Navigator.of(context).push(
          MaterialPageRoute<void>(
            builder: (_) => FileViewer(
              model: widget.model,
              worktree: widget.tab.worktreeId,
              path: path,
            ),
          ),
        );
      case NotInWorkspace():
        _flash(context.l10n.terminalNotInWorkspace);
      case null:
        break;
    }
  }

  Future<void> _openUrl(Uri uri) async {
    var ok = false;
    try {
      ok = await launchUrl(uri, mode: LaunchMode.externalApplication);
    } catch (_) {}
    if (!ok && mounted) _flash(context.l10n.terminalCantOpenLink('$uri'));
  }

  /// grok 自己在左右各留 [_grokMargin] 列空白、整屏铺底色，窄屏上再加外面的内边距显得空。
  /// 手机布局时把终端排宽 2×[_grokMargin] 列，左右各裁掉这么多，grok 的内容贴着屏幕边。
  bool get _cropGrok => _liveTab.agent == 'grok' && !_desk;

  Widget _croppedView(PosseColors c, BoxConstraints box) {
    final cell = _cellMetrics(widget.model.settings.terminalFontSize);
    final margin = cell.cellWidth * _grokMargin;
    final width = box.maxWidth + margin * 2;
    return ClipRect(
      child: Transform.translate(
        offset: Offset(-margin, 0),
        child: OverflowBox(
          alignment: Alignment.topLeft,
          minWidth: width,
          maxWidth: width,
          child: _terminalView(c),
        ),
      ),
    );
  }

  /// 电脑布局：按快照的列和行排成桌面那一块，再缩进屏幕宽度。手势在这块表面上，
  /// 不另加横向滚动，免得和终端自己的纵向滚动抢。还没有快照时先铺满。
  Widget _deskView(PosseColors c, BoxConstraints box) {
    // 程序自己铺了底色（比如 grok）时，外面的内边距接着画它的底色，不露出一圈主题色；
    // 电脑布局能缩放、平移，不往外延
    if (!_desk || _deskCols <= 0) {
      if (_cropGrok) return _croppedView(c, box);
      return _terminalView(c, backgroundBleed: _termPadding);
    }
    final font = _deskFont(box.maxWidth);
    final cell = _cellMetrics(font);
    final gridW = (_deskCols + 0.5) * cell.cellWidth;
    final gridH = _deskRows > 0
        ? (_deskRows + 0.5) * cell.cellHeight
        : box.maxHeight;
    return SizedBox.expand(
      key: _deskKey,
      child: ClipRect(
        child: GestureDetector(
          behavior: HitTestBehavior.opaque,
          // 点在格子外面的空白处：格子里的点击由 flterm 先认领，到不了这里
          onTap: _onTapDeskOutside,
          onScaleStart: _scaleStart,
          onScaleUpdate: (d) => _scaleUpdate(d, gridW, gridH, box),
          onScaleEnd: (d) => _scaleEnd(gridW, gridH, box),
          // 外面是屏幕大小的紧约束，格子要按桌面的列数排，不然 flterm 算出的列数变少、行尾折下去。
          // 平移放在 OverflowBox 里面：它按屏幕大小判断点击，里面的 Transform 再换算到格子上。
          child: OverflowBox(
            alignment: Alignment.topLeft,
            minWidth: 0,
            maxWidth: double.infinity,
            minHeight: 0,
            maxHeight: double.infinity,
            child: ValueListenableBuilder<int>(
              valueListenable: _pose,
              builder: (context, _, child) => Transform(
                alignment: Alignment.topLeft,
                transform: Matrix4.identity()
                  ..translateByDouble(_panX, _panY, 0, 1)
                  ..scaleByDouble(_pinch, _pinch, 1, 1),
                child: child,
              ),
              child: SizedBox(
                width: gridW,
                height: gridH,
                child: _terminalView(
                  c,
                  fontSize: font,
                  scrollPhysics: const NeverScrollableScrollPhysics(),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }

  /// 电脑布局静止时的字号：缩进屏幕宽度，再乘吸定的倍数。
  double _deskFont(double width) {
    final base = widget.model.settings.terminalFontSize;
    final zoom = widget.model.settings.deskZoom;
    final baseCell = _cellMetrics(base);
    // 多留半格，免得按像素取整后少算一列
    final fit = deskFitScale(
      viewportWidth: width,
      gridWidth: (_deskCols + 0.5) * baseCell.cellWidth,
    );
    return (base * fit * zoom).clamp(2.0, 64.0);
  }

  /// 终端区域顶端到最后一行内容底边的距离。
  double _contentBottom(double width) {
    final rows = _contentRows.value;
    if (_cropGrok) {
      return rows *
          _cellMetrics(widget.model.settings.terminalFontSize).cellHeight;
    }
    width -= _termPadding.horizontal;
    if (!_desk || _deskCols <= 0) {
      return _termPadding.top +
          rows *
              _cellMetrics(widget.model.settings.terminalFontSize).cellHeight;
    }
    // 不算平移和捏合：键盘弹着时上下拖动照常平移，不被挪动抵消
    final cell = _cellMetrics(_deskFont(width));
    return _termPadding.top + rows * cell.cellHeight;
  }

  RenderBox? get _deskBox {
    final box = _deskKey.currentContext?.findRenderObject();
    if (box is RenderBox && box.hasSize) return box;
    return null;
  }

  void _scaleStart(ScaleStartDetails _) {
    _pinching = false;
  }

  void _scaleUpdate(
    ScaleUpdateDetails details,
    double gridW,
    double gridH,
    BoxConstraints box,
  ) {
    // Posse: 鼠标跟踪时这一指也不交给程序拖选，滑动仍平移和滚动。
    final render = _deskBox;
    if (render == null) return;
    final local = render.globalToLocal(details.focalPoint);
    if (details.pointerCount < 2 && _controller.hasSelection) return;
    if (details.pointerCount >= 2) {
      if (!_pinching) {
        // 第二指落下时才记下锚点，单指平移不占用这个点
        _pinching = true;
        _controller.clearSelection();
        _pinchScale0 = details.scale == 0 ? 1 : details.scale;
        _focalContent = Offset(
          (local.dx - _panX) / _pinch,
          (local.dy - _panY) / _pinch,
        );
      }
      final zoom = widget.model.settings.deskZoom;
      final raw = details.scale / _pinchScale0;
      final lo = deskZoomStops.first / zoom;
      final hi = deskZoomStops.last / zoom;
      final next = raw.clamp(lo, hi);
      _pinch = next;
      _panX = local.dx - _focalContent.dx * next;
      _panY = local.dy - _focalContent.dy * next;
      final clamped = clampDeskPan(
        panX: _panX,
        panY: _panY,
        contentWidth: gridW * next,
        contentHeight: gridH * next,
        viewportWidth: box.maxWidth,
        viewportHeight: box.maxHeight,
      );
      _panX = clamped.x;
      _panY = clamped.y;
      _pose.value++;
      return;
    }
    if (_pinching) {
      _commitPinch(gridW, gridH, box);
      return;
    }
    if (details.focalPointDelta.distance > 0) _dismissKeyboardOnScroll();
    final drag = deskDrag(
      panX: _panX,
      panY: _panY,
      dx: details.focalPointDelta.dx,
      dy: details.focalPointDelta.dy,
      contentWidth: gridW * _pinch,
      contentHeight: gridH * _pinch,
      viewportWidth: box.maxWidth,
      viewportHeight: box.maxHeight,
    );
    _panX = drag.panX;
    _panY = drag.panY;
    _scrollDesk(drag.scrollDy);
    _pose.value++;
  }

  void _scaleEnd(double gridW, double gridH, BoxConstraints box) {
    if (_pinching) _commitPinch(gridW, gridH, box);
  }

  /// 松手吸到固定档，按新倍数重排字号。锚点按捏合开始时按住的那一格换算。
  void _commitPinch(double gridW, double gridH, BoxConstraints box) {
    final zoom = widget.model.settings.deskZoom;
    final pinch = _pinch;
    final next = snapDeskZoom(zoom * pinch);
    final k = zoom == 0 ? 1.0 : next / zoom;
    _pinch = 1;
    _pinching = false;
    _panX += _focalContent.dx * (pinch - k);
    _panY += _focalContent.dy * (pinch - k);
    final clamped = clampDeskPan(
      panX: _panX,
      panY: _panY,
      contentWidth: gridW * k,
      contentHeight: gridH * k,
      viewportWidth: box.maxWidth,
      viewportHeight: box.maxHeight,
    );
    _panX = clamped.x;
    _panY = clamped.y;
    if (next != zoom) {
      widget.model.updateSettings((s) => s.deskZoom = next);
    }
    if (mounted) setState(() {});
  }

  void _scrollDesk(double dy) {
    if (dy == 0 || !_scroll.hasClients) return;
    final pos = _scroll.position;
    if (!pos.minScrollExtent.isFinite || !pos.maxScrollExtent.isFinite) {
      // 备用屏幕没有回滚范围。改像素后由终端换成滚轮或方向键。
      pos.jumpTo(pos.pixels - dy);
      return;
    }
    final next = (pos.pixels - dy).clamp(
      pos.minScrollExtent,
      pos.maxScrollExtent,
    );
    if (next != pos.pixels) pos.jumpTo(next);
  }

  /// 电脑布局收到与本地 flterm 实际尺寸不同的快照时，先等下一帧 layout 让 flterm 完成 resize 再写入，
  /// 期间到达的后续输出也按序暂存；后台停帧或队列超限时丢弃暂存，回前台时 _schedule(fresh: true) 会重取快照。
  static const _maxPendingBytes = 256 << 10;
  List<TermBytes>? _pendingPieces;
  var _pendingBytes = 0;
  var _pendingToken = 0;

  void _clearPendingPieces({bool markDirtyIfDropped = false}) {
    if (markDirtyIfDropped &&
        _pendingPieces != null &&
        _pendingPieces!.isNotEmpty) {
      _dirty = true;
      _forceFullSnapshot = true;
    }
    _pendingPieces = null;
    _pendingBytes = 0;
    _pendingToken++;
  }

  /// 快照带着终端的列数和行数：电脑布局按它排，电脑那边改了窗口大小会重发快照。
  void _applyPiece(TermBytes piece) {
    final deskMetaChanged =
        piece.snapshot &&
        piece.cols > 0 &&
        (piece.cols != _deskCols || piece.rows != _deskRows);
    if (deskMetaChanged) {
      setState(() {
        _deskCols = piece.cols;
        _deskRows = piece.rows;
        _panX = 0;
        _panY = 0;
        _pinch = 1;
      });
    }
    final needsLayout =
        _desk &&
        piece.snapshot &&
        piece.cols > 0 &&
        (piece.cols != _viewCols ||
            (piece.rows > 0 && piece.rows != _viewRows));
    if (needsLayout) {
      if (_wentAway) {
        _dirty = true;
        _forceFullSnapshot = true;
        _clearPendingPieces();
        return;
      }
      final gen = _gen;
      final token = ++_pendingToken;
      _pendingPieces = [piece];
      // Posse: 快照本身可能含大体积 PNG 图片，不计入后续增量输出配额，避免首帧前到达输出时误清快照。
      _pendingBytes = 0;
      if (!deskMetaChanged) setState(() {});
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (!mounted || gen != _gen || token != _pendingToken || !_desk) return;
        final queued = _pendingPieces;
        _pendingPieces = null;
        _pendingBytes = 0;
        if (queued == null) return;
        for (final item in queued) {
          _writePiece(item);
        }
      });
      return;
    }
    if (_pendingPieces != null) {
      if (_wentAway) {
        _dirty = true;
        _forceFullSnapshot = true;
        _clearPendingPieces();
        return;
      }
      if (piece.snapshot) {
        _pendingPieces = [piece];
        _pendingBytes = 0;
        return;
      }
      if (_pendingBytes + piece.bytes.length > _maxPendingBytes) {
        _dirty = true;
        _forceFullSnapshot = true;
        _clearPendingPieces();
        // 增量积压超限时主动重取一份最新快照，避免静默清空待写快照造成白屏。
        _schedule(fresh: true);
        return;
      }
      _pendingPieces!.add(piece);
      _pendingBytes += piece.bytes.length;
      return;
    }
    _writePiece(piece);
  }

  void _writePiece(TermBytes piece) {
    // 快照不清屏，是从左上角逐行盖上去的。重新订阅或电脑改了尺寸时本地终端里还有旧画面，
    // 先完全复位、清掉回滚，不然没盖到的格子留成碎片，回滚区也会重复一份
    if (piece.snapshot) {
      _controller.clearSelection();
      _cursorAnchor.invalidateLearnedOffset();
      final okReset = _apply(_resetBytes);
      final okBody = _apply(piece.bytes);
      if (okReset && okBody) {
        if (piece.epoch > 0) _termEpoch = piece.epoch;
        _lastSeq = piece.seq;
        _dirty = false;
        _forceFullSnapshot = false;
      } else {
        _dirty = true;
        _forceFullSnapshot = true;
      }
      if (!_painted) setState(() => _painted = true);
      return;
    }
    if (piece.seq > 0 &&
        _lastSeq != null &&
        piece.seq - piece.bytes.length != _lastSeq) {
      _dirty = true;
      _forceFullSnapshot = true;
    }
    final ok = _apply(piece.bytes);
    if (ok) {
      if (piece.seq > 0) _lastSeq = piece.seq;
    } else {
      _dirty = true;
      _forceFullSnapshot = true;
    }
  }

  /// 新订阅从快照开始，切开的半个字符不能接到上一次的输出上。
  var _bullets = BulletFix();

  /// 电脑那边程序按它配色的终端颜色，没收到（旧版常驻进程）时照手机主题画。
  TermColors? _colors;

  bool _apply(Uint8List bytes) {
    _applying = true;
    try {
      _controller.write(_bullets.apply(bytes));
      return true;
    } catch (error) {
      if (mounted) setState(() => _notice = friendlyError(error, context.l10n));
      return false;
    } finally {
      _applying = false;
    }
  }

  void _onOutput(Uint8List bytes) {
    if (_applying || bytes.isEmpty) return;
    unawaited(_send(bytes));
  }

  /// 备用屏滚轮/方向键高频发送：走静默模式，网络偶发抖动时不连弹错误提示条。
  void _onScrollOutput(Uint8List bytes) {
    if (_applying || bytes.isEmpty) return;
    unawaited(_send(bytes, silent: true));
  }

  bool _shouldDeferFresh() {
    final isAlternate =
        _controller.activeScreen == flterm.TerminalScreen.alternate;
    var hasScrollback = false;
    var atBottom = true;
    if (_scroll.hasClients) {
      final pos = _scroll.position;
      if (pos.hasContentDimensions &&
          pos.hasPixels &&
          pos.maxScrollExtent.isFinite) {
        hasScrollback = pos.maxScrollExtent > 1.0;
        // 贴底阈值与渲染层 _stickToBottom（一格行高）对齐，避免停在距底 3px..1 行间漏刷。
        final cellHeight = mounted
            ? _cellMetrics(widget.model.settings.terminalFontSize).cellHeight
            : 0.0;
        final bottomSlop = math.max(2.0, cellHeight);
        atBottom = (pos.maxScrollExtent - pos.pixels) <= bottomSlop;
      }
    }
    return shouldDeferFreshSnapshot(
      scrolling: _userScrolling,
      atBottom: atBottom,
      isAlternate: isAlternate,
      hasScrollback: hasScrollback,
    );
  }

  void _onScrollPositionChanged() {
    // 有选区时让复制条和两端把手跟随主屏亚行平移；无选区时零重建。
    if (_controller.hasSelection) _pose.value++;
    if (_deferredFresh && !_userScrolling && !_shouldDeferFresh()) {
      _armDeferredFreshFlush();
    }
  }

  void _armDeferredFreshFlush() {
    _deferredFreshTimer?.cancel();
    _deferredFreshTimer = Timer(const Duration(milliseconds: 800), () {
      if (!mounted || !_deferredFresh || _ended) return;
      if (_shouldDeferFresh()) return;
      _deferredFresh = false;
      _schedule(fresh: true);
    });
  }

  /// 主屏亚行平移 + 越界回弹纵移量（与 TerminalRenderBox._scrollPaintOffsetY 一致），供选区浮层对齐。
  double _scrollSubOffsetY(double cellHeight) {
    if (cellHeight <= 0 ||
        _controller.activeScreen == flterm.TerminalScreen.alternate ||
        !_scroll.hasClients) {
      return 0.0;
    }
    final pos = _scroll.position;
    if (!pos.hasPixels ||
        !pos.hasContentDimensions ||
        !pos.maxScrollExtent.isFinite) {
      return 0.0;
    }
    final maxExtent = pos.maxScrollExtent;
    final rawPixels = pos.pixels;
    final clamped = rawPixels.clamp(0.0, maxExtent);
    final scrollbackRows = (maxExtent / cellHeight).round();
    final targetRow = scrollbackRows > 0
        ? (clamped / cellHeight).floor().clamp(0, scrollbackRows)
        : 0;
    final subY = scrollbackRows > 0 && targetRow < scrollbackRows
        ? (clamped - targetRow * cellHeight).clamp(0.0, cellHeight)
        : 0.0;
    final overscroll = rawPixels - clamped;
    return -(subY + overscroll);
  }

  /// 快捷键栏的「发送文件」：相册里的照片或视频、拍照、「文件」App 里的，传到电脑上后把路径打进终端。
  Future<void> _sendFile() async {
    if (widget.model.rpc == null || _busy) return;
    // 选文件的面板和相册都不需要键盘，挡着反而看不见；并按发起时的目的地锁定去向。
    final toDraft = _draftVisible;
    _dismissKeyboard();
    setState(() => _busy = true);
    try {
      final ask = await askFileSource(context);
      if (ask == null || !mounted) return;
      final files = await pickAskedFiles(ask);
      if (files.isEmpty || !mounted) return;
      final uploaded = <ComposerAttachment>[];
      var previewBudget =
          maxTrayPreviewBytes - trayPreviewBytes(_draftAttachments);
      setState(() {
        _upload = (0, files.length, 0);
        _uploadFile = true;
      });
      try {
        for (final (i, file) in files.indexed) {
          if (!mounted) return;
          setState(() => _upload = (i, files.length, 0));
          // 每份开始时取当前连接：选文件或传前几份期间可能升级、重连过
          final path = await uploadOnCurrent(
            () => mounted ? widget.model.rpc : null,
            (rpc) => uploadFile(
              rpc,
              file,
              onProgress: (done) {
                if (mounted) setState(() => _upload = (i, files.length, done));
              },
            ),
          );
          if (!mounted) return;
          final displayName = uploadName(file.name);
          final isImg = isImageFile(displayName);
          final preview = (toDraft || _draftVisible) && isImg
              ? await readImagePreviewBytes(
                  file,
                  remainingBudget: previewBudget,
                )
              : null;
          if (preview != null) previewBudget -= preview.length;
          int? sizeBytes;
          try {
            sizeBytes = await file.length();
          } catch (_) {}
          uploaded.add(
            ComposerAttachment(
              name: displayName,
              bytes: preview,
              remotePath: path,
              sizeBytes: sizeBytes,
              isImage: isImg,
              refNumber: (toDraft || _draftVisible)
                  ? _nextDraftAttachmentRef(hasPending: uploaded.isNotEmpty)
                  : null,
            ),
          );
        }
      } finally {
        if (mounted) {
          setState(() => _upload = null);
          // 中间某个传失败了，已经传上去的几个附件照样保留（报错由外层显示）
          if (uploaded.isNotEmpty) {
            _deliverUploadedAttachments(uploaded, toDraft: toDraft);
          }
        }
      }
    } catch (error) {
      if (mounted) _flash(friendlyError(error, context.l10n));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// 交付已上传附件：发起或完成时草稿栏开着都收进草稿托盘（中途收起了就重新展开），
  /// 不再把长路径裸塞进文本框；无草稿栏直输模式下仍直接粘贴短路径到 PTY。
  void _deliverUploadedAttachments(
    List<ComposerAttachment> items, {
    required bool toDraft,
  }) {
    if (toDraft || _draftVisible) {
      setState(() {
        if (!_draftVisible) _draftOpen = true;
        _draftAttachments.addAll(items);
      });
      _persistDraft();
    } else {
      final text = items
          .map((a) => a.remotePath)
          .whereType<String>()
          .where((p) => p.isNotEmpty)
          .map(shellPath)
          .join(' ');
      if (text.isNotEmpty) _controller.paste(text);
    }
  }

  /// 文字交给终端自己的粘贴（不回车）。图片上传后只把路径打进去，和发送图片一样。
  Future<void> _pasteClipboard() async {
    if (widget.model.rpc == null || _busy) return;
    final toDraft = _draftVisible;
    setState(() => _busy = true);
    try {
      final paste = await readClipboardPaste();
      if (!mounted) return;
      if (paste.isText) {
        if (toDraft || _draftVisible) {
          if (!_draftVisible) setState(() => _draftOpen = true);
          _insertRawIntoDraft(paste.text!);
        } else {
          _controller.paste(paste.text!);
        }
        return;
      }
      if (paste.isImage) {
        await _typeImagePath(paste.image!, toDraft: toDraft);
        return;
      }
      _flash(context.l10n.terminalClipboardEmpty);
    } catch (error) {
      if (mounted) _flash(friendlyError(error, context.l10n));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _typeImagePath(Uint8List bytes, {required bool toDraft}) async {
    setState(() {
      _upload = (0, 1, 0);
      _uploadFile = false;
    });
    final String path;
    try {
      path = await uploadOnCurrent(
        () => mounted ? widget.model.rpc : null,
        (rpc) => uploadImage(
          rpc,
          bytes,
          onProgress: (done) {
            if (mounted) setState(() => _upload = (0, 1, done));
          },
        ),
      );
    } finally {
      if (mounted) setState(() => _upload = null);
    }
    if (!mounted) return;
    _deliverUploadedAttachments([
      ComposerAttachment(
        name: '',
        bytes: bytes,
        remotePath: path,
        sizeBytes: bytes.length,
        isImage: true,
        refNumber: (toDraft || _draftVisible)
            ? _nextDraftAttachmentRef()
            : null,
      ),
    ], toDraft: toDraft);
  }

  /// 专用键和自定义键按程序当前的光标键模式编码，见 [cursorKeysApp]。
  /// Android 开启输入法联想后，未确认的英文单词可能停留在本地组合态：
  /// Ctrl+C 丢弃未提交预编辑，其余功能键（Tab/Enter/方向键等）先取出预编辑拼在前面按序发出。
  Future<void> _sendKey(List<int> bytes, {bool enter = false}) {
    final encoded = _controller.modeGet(const TerminalMode.cursorKeys())
        ? cursorKeysApp(bytes)
        : bytes;
    if (bytes.length == 1 && bytes[0] == 0x03) {
      _controller.discardComposition();
      return _send(encoded, enter: enter);
    }
    final pending = _controller.takeComposition();
    if (pending.isEmpty) {
      return _send(encoded, enter: enter);
    }
    return _send([...utf8.encode(pending), ...encoded], enter: enter);
  }

  /// 快捷键栏的「清空」：按 [clearKeyTarget] 在草稿栏和远端终端输入框之间分流。
  void _onClearKey() {
    switch (clearKeyTarget(
      terminalFocused: _focus.hasFocus,
      draftVisible: _draftVisible,
      draftHasText:
          _draftController.text.isNotEmpty || _draftAttachments.isNotEmpty,
    )) {
      case ClearKeyTarget.draft:
        _draftController.clear();
        if (_draftAttachments.isNotEmpty) {
          setState(_draftAttachments.clear);
        }
        _persistDraft();
      case ClearKeyTarget.terminal:
        unawaited(_clearTerminalInput());
    }
  }

  /// 清空远端终端的输入框：agent 的输入框可能有好几行，分两次发 [clearLines]，最多清 40 行；
  /// shell 只删当前行，在空行上退格会响铃。
  Future<void> _clearTerminalInput() async {
    _controller.discardComposition();
    final agent = _liveTab.agent;
    if (agent == null) return _send(const [0x05, 0x15]);
    // 一个键一个键地送，20 行就要 1 秒多，只送一次
    if (sendsKeysOneByOne(agent)) {
      return _send(
        [],
        keys: [
          for (final b in clearLines()) [b],
        ],
      );
    }
    await _send(clearLines());
    await _send(clearLines());
  }

  QuickCommandsData? _cachedQuickCommands;
  String? _cachedQuickCommandsLocale;
  var _openingQuickCommands = false;
  var _openingSnippets = false;

  /// 打开当前 agent 的快捷命令面板，选中后不清空不回车直接填入底部草稿输入框。
  Future<void> _openQuickCommands() async {
    final agent = _liveTab.agent;
    if (_openingQuickCommands ||
        agent == null ||
        agent.isEmpty ||
        _ended) {
      return;
    }
    _openingQuickCommands = true;
    try {
      _dismissKeyboard();
      final locale = posseLocale();
      final cached =
          _cachedQuickCommands?.agent == agent &&
              _cachedQuickCommandsLocale == locale
          ? _cachedQuickCommands
          : null;
      final picked = await showQuickCommandsSheet(
        context,
        model: widget.model,
        terminalId: widget.tab.terminalId,
        agent: agent,
        allowSend: !_ended && widget.model.rpc != null,
        initialData: cached,
        load: () async {
          final rpc = widget.model.rpc;
          if (rpc == null) return null;
          final fresh = await fetchQuickCommands(
            rpc,
            terminalId: widget.tab.terminalId,
            agent: agent,
          );
          if (fresh != null) {
            _cachedQuickCommands = fresh;
            _cachedQuickCommandsLocale = locale;
          }
          return fresh;
        },
      );
      if (!mounted || _ended || picked == null) return;
      if (picked.isSnippet) {
        await _applyPickedSnippet(
          SnippetPickResult(text: picked.text, send: picked.send),
        );
        return;
      }
      if (picked.text.isEmpty) return;
      _insertSelectionToDraft(picked.text);
    } finally {
      _openingQuickCommands = false;
    }
  }

  Future<void> _applyPickedSnippet(SnippetPickResult picked) async {
    final clean = sanitizeSnippetForTerminal(picked.text);
    if (clean.isEmpty) return;
    if (!picked.send) {
      _insertSelectionToDraft(clean);
      return;
    }
    final tab = _liveTab;
    final l = context.l10n;
    if (agentStateOf(tab.state) == AgentState.waiting) {
      _flash(l.snippetsAgentWaiting);
      return;
    }
    if ((tab.agent ?? '').isEmpty) {
      final ok = await showPosseConfirm(
        context,
        title: l.snippetsSendShellTitle,
        body: l.snippetsSendShellBody,
        confirm: l.snippetsSend,
      );
      if (!ok || !mounted || _ended) return;
    }
    final rpc = widget.model.rpc;
    if (rpc == null) return;
    final outcome = await sendTerminal(
      rpc,
      terminal: widget.tab.terminalId,
      text: clean,
      enter: true,
    );
    if (!mounted) return;
    final note = sendOutcomeText(l, outcome);
    if (note.isNotEmpty) _flash(note);
  }

  Future<void> _openSnippets() async {
    if (_openingSnippets || _ended) return;
    _openingSnippets = true;
    try {
      _dismissKeyboard();
      final picked = await showSnippetsSheet(
        context,
        model: widget.model,
        allowSend: !_ended && widget.model.rpc != null,
      );
      if (!mounted || _ended || picked == null) return;
      await _applyPickedSnippet(picked);
    } finally {
      _openingSnippets = false;
    }
  }

  /// [keys] 不为空时代替 [bytes]，见 [sendTerminal]。
  Future<void> _send(
    List<int> bytes, {
    bool enter = false,
    List<List<int>>? keys,
    bool silent = false,
  }) async {
    final rpc = widget.model.rpc;
    if (rpc == null || _ended || (bytes.isEmpty && keys == null)) return;
    final outcome = await sendTerminal(
      rpc,
      terminal: widget.tab.terminalId,
      raw: keys == null ? bytes : null,
      keys: keys,
      enter: enter,
    );
    if (!mounted || silent) return;
    final note = sendOutcomeText(context.l10n, outcome);
    if (note.isEmpty) return;
    _flash(note);
  }

  SessionTab? get _modelTab {
    for (final tab in widget.model.tabs[widget.tab.worktreeId] ?? const []) {
      if (tab.terminalId == widget.tab.terminalId) return tab;
    }
    return null;
  }

  /// 终端存活态以 terminal.subscribe 服务端流为准（收到 end 或 not_found 才判结束），
  /// 仅在本地缓存明确观测到该终端已转为休眠态（parked）时提前判结束；
  /// 不以「model.tabs 缓存中缺失」反推已结束，避免新建会话或低频轮询滞后期间误阻断订阅。
  bool get _ended {
    if (widget.model.rpc == null) return false;
    final current = _modelTab;
    if (current != null && current.parked) return true;
    return _streamEnded;
  }

  /// 首页轮询缓存里找这个终端的元信息，状态跟着变；找不到就用打开时的。
  /// 若最初以 unlisted 后台 worker 身份打开，即使被固定出现在 model.tabs，也要保留 unlisted 标记，
  /// 避免切到对话页或后续取消固定时丢失标记导致误判已结束。
  SessionTab get _liveTab {
    final tab = _modelTab;
    if (tab != null) {
      return widget.tab.unlisted ? tab.withUnlisted() : tab;
    }
    return widget.tab;
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Scaffold(
      // 终端外面露出来的空白（电脑布局缩小后的上下）接着终端的底色
      backgroundColor: _colors?.background ?? c.card,
      appBar: AppBar(
        backgroundColor: c.band,
        titleSpacing: 0,
        title: SessionTitle(tab: _liveTab, model: widget.model, ended: _ended),
        actions: [
          FilesButton(
            model: widget.model,
            worktree: widget.tab.worktreeId,
            title: worktreePath(widget.model, widget.tab.worktreeId),
          ),
          // 切到对话放进"更多"里，顶栏只留文件和更多
          IconButton(
            tooltip: context.l10n.commonMore,
            icon: const ReiconView(Reicons.more),
            onPressed: () async {
              final nav = Navigator.of(context);
              final openedRpc = widget.model.rpc;
              final action = await showSessionMore(
                context,
                tab: _liveTab,
                switchLabel:
                    widget.onOpenChat == null ||
                        !_liveTab.eligible ||
                        _ended ||
                        _liveTab.parked
                    ? null
                    : context.l10n.terminalSwitchToChat,
                switchIcon: Reicons.chat,
                media: hasMedia(_liveTab),
                tools: hasTools(_liveTab),
                supportsPin: widget.model.supportsPin,
                supportsRename: widget.model.supportsRename,
                supportsRestart: widget.model.supportsRestart,
                ended: _ended,
                restarting: widget.model.isRestarting(_liveTab.terminalId),
                // 打开时终端保持电脑的尺寸，手机左右滑着看；关着时按手机屏幕重排
                desk: _desk,
                onDesk: (value) {
                  widget.model.updateSettings((s) => s.deskLayout = value);
                  _clearPendingPieces();
                  // 切换布局时 Scrollable 物理属性变化可能中断拖动通知，显式复位防卡住。
                  _userScrolling = false;
                  if (!mounted) return;
                  setState(() {});
                  _schedule();
                },
              );
              if (action == null || !mounted) return;
              final current = _liveTab;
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
              if (action == 'switch' && current.eligible) {
                widget.onOpenChat?.call(current);
                return;
              }
              if (action == 'restart') {
                if (await restartSession(this.context, widget.model, current) &&
                    mounted &&
                    identical(openedRpc, widget.model.rpc)) {
                  _endOnRpc = null;
                  _reattachAfterEnd = false;
                  _streamEndedAt = null;
                  if (_streamEnded ||
                      _notice == this.context.l10n.terminalExited) {
                    setState(() {
                      _streamEnded = false;
                      if (_notice == this.context.l10n.terminalExited) {
                        _notice = null;
                      }
                    });
                  }
                  _schedule(fresh: true);
                }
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
      ),
      // 键盘弹出时终端不跟着变矮：行数不变，电脑上的 agent 不用按新尺寸重画。
      // 快捷键栏贴着键盘，终端整体往上挪到最后一行内容露出来，挪出顶端的部分裁掉
      resizeToAvoidBottomInset: false,
      body: LayoutBuilder(
        builder: (context, body) {
          final keyboard = MediaQuery.viewInsetsOf(context).bottom;
          final safe = MediaQuery.viewPaddingOf(context).bottom;
          final keyboardUp = keyboard > 0;
          final dock = resolveTerminalDock(
            draftPinned: _draftPinned,
            draftOpen: _draftOpen,
            keyboardUp: keyboardUp,
            terminalFocused: _focus.hasFocus,
            manualKeyBarOpen: _manualKeyBarOpen,
          );
          final showDraft = dock.showDraft || _draftSwitchPending;
          final showKeyBar = dock.showKeyBar;
          // 常驻草稿模式默认以单行草稿栏（56px）为终端静态基准；开启默认展开快捷键栏时一并预留 40px 避免首帧遮挡底行；
          // 临时展开/收起快捷键栏或切去 PTY 直输均通过 covered 走 keyboardLift，不触发 PTY resize。
          final baseDock = _draftPinned
              ? terminalDraftBarBaseHeight +
                    (_keyBarPinned ? _keyBarHeight : 0.0)
              : _keyBarHeight;
          final height = math.max(0.0, body.maxHeight - baseDock - safe);
          // 横屏时刘海和圆角那侧让开：终端只占中间，两边露出的是同色的页面底，快捷键栏自己让
          final side = MediaQuery.paddingOf(context);
          final width = body.maxWidth - side.horizontal;
          // 底部底栏总占用高度（不含键盘/安全区）：用于计算 keyboardLift 与浮层避让。
          final barBottom = math.max(keyboard, safe);
          final draftEffectiveH = showDraft
              ? (_draftHeight > 0 ? _draftHeight : terminalDraftBarBaseHeight)
              : 0.0;
          final activeDockHeight =
              (showKeyBar ? _keyBarHeight : 0.0) + draftEffectiveH;
          final covered = ((barBottom + activeDockHeight) - (safe + baseDock))
              .clamp(0.0, height);
          final visibleHeight = math.max(0.0, height - covered);
          final gestureRight = MediaQuery.systemGestureInsetsOf(context).right;
          final ghostRight = side.right + math.max(16.0, gestureRight + 4.0);
          final ghostBottom = resolveGhostBottomOffset(
            dockTop: barBottom + activeDockHeight,
            visibleHeight: visibleHeight,
            handleSize: TerminalGhostHandle.handleSize,
          );
          return Stack(
            children: [
              Positioned(
                key: const ValueKey('terminal-slot-surface'),
                top: 0,
                left: side.left,
                right: side.right,
                height: height,
                child: ClipRect(
                  child: ListenableBuilder(
                    listenable: _contentRows,
                    builder: (context, child) {
                      final lift = keyboardLift(
                        contentBottom: _contentBottom(width),
                        visible: visibleHeight,
                        covered: covered,
                      );
                      return Transform.translate(
                        offset: Offset(0, -lift),
                        child: child,
                      );
                    },
                    child: NotificationListener<ScrollNotification>(
                      onNotification: (n) {
                        if (n is ScrollStartNotification) {
                          _userScrolling = true;
                          _deferredFreshTimer?.cancel();
                          _wakeGhost();
                          if (n.dragDetails != null) _dismissKeyboardOnScroll();
                        } else if (n is ScrollEndNotification) {
                          _userScrolling = false;
                          if (_deferredFresh && !_shouldDeferFresh()) {
                            _armDeferredFreshFlush();
                          }
                        }
                        return false;
                      },
                      child: ScrollConfiguration(
                        // 终端自带避让选区把手与备用屏感知的 TerminalScrollbar，关闭全局自动滚动条避免双重叠加。
                        behavior: ScrollConfiguration.of(
                          context,
                        ).copyWith(scrollbars: false),
                        child: _terminalArea(c),
                      ),
                    ),
                  ),
                ),
              ),
              if (!_painted && _notice == null && !_ended)
                Positioned(
                  key: const ValueKey('terminal-slot-loader'),
                  top: 0,
                  left: side.left,
                  right: side.right,
                  height: height,
                  child: const IgnorePointer(
                    child: Center(child: PosseLoader()),
                  ),
                ),
              // 提示和上传进度浮在看得见的那块终端上面，不跟着终端挪：
              // 占布局的话终端会变矮，agent 跟着重排。复制按钮贴着选区，跟着画面挪。
              if (_upload case final upload?)
                Positioned(
                  key: const ValueKey('terminal-slot-upload'),
                  left: side.left,
                  right: side.right,
                  bottom: barBottom + activeDockHeight + 12,
                  child: UploadBar(
                    index: upload.$1,
                    count: upload.$2,
                    done: upload.$3,
                    files: _uploadFile,
                  ),
                ),
              if (_notice != null)
                Positioned(
                  key: const ValueKey('terminal-slot-notice'),
                  top: 12,
                  left: side.left + 4,
                  right: side.right + 4,
                  child: NoticeBar(
                    _notice!,
                    floating: true,
                    onClose: () => _flash(null),
                  ),
                ),
              Positioned(
                key: const ValueKey('terminal-slot-selection'),
                top: 0,
                bottom: 0,
                left: side.left,
                right: side.right,
                child: ListenableBuilder(
                  listenable: _moving,
                  builder: (context, _) =>
                      _selectionChrome(width, height, covered),
                ),
              ),
              Positioned(
                key: const ValueKey('terminal-slot-scrollbar'),
                top: 0,
                right: side.right,
                height: visibleHeight,
                child: TerminalScrollbar(
                  controller: _scroll,
                  metricsListenable: _controller,
                  color: _colors?.foreground ?? c.text,
                  isDisabled: () => _controller.hasSelection,
                ),
              ),
              // 右侧「小幽灵」双模手柄（短按专属轨 / 按住拖出 7 键上下文弧环）
              Positioned.fill(
                key: const ValueKey('terminal-slot-ghost'),
                child: ListenableBuilder(
                  listenable: widget.model.deskPip,
                  builder: (context, _) {
                    final pip = widget.model.deskPip;
                    final canWatchDesk =
                        widget.model.rpc != null &&
                        deskSupported &&
                        widget.model.settings.deskWatch &&
                        widget.model.currentDeskSupported;
                    return TerminalGhostHandle(
                      agent: _liveTab.agent,
                      showMedia: hasMedia(_liveTab),
                      canAttach: widget.model.rpc != null && !_busy && !_ended,
                      bottomOffset: ghostBottom,
                      rightOffset: ghostRight,
                      wakeSignal: _ghostWake,
                      pipActive: pip.visible,
                      onRailOpening: _dismissKeyboard,
                      onSwitchSession: () => unawaited(
                        showTerminalSessionSwitcherSheet(
                          context,
                          model: widget.model,
                          current: _liveTab,
                          onSelect: _switchToSession,
                        ),
                      ),
                      onDeskPip: (canWatchDesk || pip.visible)
                          ? () {
                              _dismissKeyboard();
                              if (pip.visible &&
                                  (!pip.docked || !canWatchDesk)) {
                                unawaited(pip.close());
                              } else if (canWatchDesk) {
                                unawaited(
                                  pip.open(
                                    initialSize: MediaQuery.sizeOf(context),
                                    initialPadding: MediaQuery.viewPaddingOf(
                                      context,
                                    ),
                                  ),
                                );
                              }
                            }
                          : null,
                      onDeskFullscreen: canWatchDesk
                          ? () {
                              _dismissKeyboard();
                              unawaited(
                                openDeskFullscreen(
                                  Navigator.of(context),
                                  widget.model,
                                ),
                              );
                            }
                          : null,
                      onAttach: widget.model.rpc == null || _busy || _ended
                          ? null
                          : () => unawaited(_sendFile()),
                      onMedia: () {
                        _dismissKeyboard();
                        Navigator.of(context).push(
                          MaterialPageRoute<void>(
                            builder: (_) =>
                                MediaScreen(model: widget.model, tab: _liveTab),
                          ),
                        );
                      },
                      onGit: () {
                        _dismissKeyboard();
                        Navigator.of(context).push(
                          MaterialPageRoute<void>(
                            builder: (_) => TerminalGitScreen(
                              model: widget.model,
                              worktreeId: widget.tab.worktreeId,
                            ),
                          ),
                        );
                      },
                      onRadialKey: (key) {
                        if (_ended) return;
                        unawaited(_sendKey(key.bytes));
                      },
                    );
                  },
                ),
              ),
              // 所有条件 Positioned 均带稳定 ValueKey，避免提示条/上传条/底栏显隐切换时
              // Flutter 错位复用节点并销毁重建草稿输入框（EditableTextState.dispose 会直接杀掉键盘）。
              if (showDraft)
                Positioned(
                  key: const ValueKey('terminal-slot-draft'),
                  left: 0,
                  right: 0,
                  bottom: showKeyBar ? barBottom + _keyBarHeight : keyboard,
                  child: Container(
                    color: c.band,
                    child: SafeArea(
                      top: false,
                      bottom: !showKeyBar,
                      child: TerminalDraftBar(
                        controller: _draftController,
                        focusNode: _draftFocus,
                        voice: _voice,
                        canSend: widget.model.rpc != null && !_ended,
                        sending: _draftSending,
                        onSend: () => unawaited(_sendDraftToTerminal()),
                        onPasteOnly: () => unawaited(_pasteDraftToTerminal()),
                        attachments: _draftAttachments,
                        onRemoveAttachment: (index) {
                          setState(() => _draftAttachments.removeAt(index));
                          _persistDraft();
                        },
                        onTapAttachment: (index) =>
                            unawaited(_onTapDraftAttachment(index)),
                        onCollapse: _draftPinned ? null : _collapseDraft,
                        onToggleKeyBar: dock.showExpandKeysInDraft
                            ? () => setState(
                                () => _manualKeyBarOpen = !_manualKeyBarOpen,
                              )
                            : null,
                        keyBarOpen: _manualKeyBarOpen,
                        animate: !_draftPinned,
                        onHeightChanged: (h) {
                          if (!mounted || (_draftHeight - h).abs() < 0.5) {
                            return;
                          }
                          setState(() => _draftHeight = h);
                        },
                      ),
                    ),
                  ),
                ),
              if (showKeyBar)
                Positioned(
                  key: const ValueKey('terminal-slot-keybar'),
                  left: 0,
                  right: 0,
                  bottom: keyboard,
                  child: ListenableBuilder(
                    listenable: Listenable.merge([_draftController, _voice]),
                    builder: (context, _) => TerminalKeyBar(
                      model: widget.model,
                      onKey: _sendKey,
                      onQuickCommands: () => unawaited(_openQuickCommands()),
                      showQuickCommands:
                          (_liveTab.agent?.isNotEmpty ?? false) && !_ended,
                      onSnippets: _ended ? null : () => unawaited(_openSnippets()),
                      onClear: _onClearKey,
                      onCustom: (key) => _sendKey(key.bytes, enter: key.enter),
                      onImage: widget.model.rpc == null || _busy
                          ? null
                          : _sendFile,
                      onPaste: widget.model.rpc == null || _busy
                          ? null
                          : _pasteClipboard,
                      onVoice: _onVoiceKey,
                      onSwitchToDraft: dock.showSwitchToDraft
                          ? _switchToDraftFromKeyBar
                          : null,
                      draftOpen: _draftOpen,
                      hasDraft:
                          _draftController.text.trim().isNotEmpty ||
                          _draftAttachments.isNotEmpty,
                      voicePending: _voice.hasFailedRetry,
                      voiceActive: _voice.isBusy,
                      showKeyboard: !showDraft,
                      keyboardUp: keyboardUp,
                      onKeyboard: _toggleKeyboard,
                    ),
                  ),
                ),
            ],
          );
        },
      ),
    );
  }

  Widget _selectionChrome(double width, double height, double covered) {
    final cell = _cellMetrics(
      _desk && _deskCols > 0
          ? _deskFont(width - _termPadding.horizontal)
          : widget.model.settings.terminalFontSize,
    );
    return SelectionChrome(
      controller: _controller,
      width: width,
      height: height,
      covered: covered,
      cellWidth: cell.cellWidth,
      cellHeight: cell.cellHeight,
      padLeft: _cropGrok ? 0 : _termPadding.left,
      padTop: _cropGrok ? 0 : _termPadding.top,
      lift: keyboardLift(
        contentBottom: _contentBottom(width),
        visible: height - covered,
        covered: covered,
      ),
      pinch: _desk ? _pinch : 1,
      panX: _desk ? _panX : 0,
      panY:
          (_desk ? _panY : 0) +
          _scrollSubOffsetY(cell.cellHeight) * (_desk ? _pinch : 1),
      cropX: _cropGrok ? cell.cellWidth * _grokMargin : 0,
      onInsert: _ended ? null : _insertSelectionToDraft,
    );
  }

  Widget _terminalArea(PosseColors c) {
    return Padding(
      padding: _cropGrok ? EdgeInsets.zero : _termPadding,
      child: LayoutBuilder(
        builder: (context, constraints) {
          _notePhoneBox(constraints);
          return _deskView(c, constraints);
        },
      ),
    );
  }
}

/// 终端的颜色照电脑窗口的终端（[colors]，程序按它配色），等宽字体用 Menlo。
/// 没有 [colors] 时（旧版常驻进程）底色和卡片一致、前景用 Posse 的文字色，
/// 这时程序按电脑的深浅配色、手机可能是另一种，字色和底色至少差 3 倍对比度，免得暗灰、黄色字糊进底色。
TerminalTheme terminalTheme(
  PosseColors c, {
  TermColors? colors,
  double fontSize = 12.5,
}) {
  final base = c.dark ? TerminalTheme.dark() : TerminalTheme.light();
  return TerminalTheme(
    palette: colors == null
        ? ColorPalette(
            ansiColors: base.palette.ansiColors,
            background: c.card,
            foreground: c.text,
          )
        : ColorPalette(
            ansiColors: colors.palette,
            background: colors.background,
            foreground: colors.foreground,
          ),
    cursor: colors?.cursor == null
        ? base.cursor
        : CursorTheme(
            color: DynamicColor.fixed(colors!.cursor!),
            text: _cursorTextColor(colors.cursor!, colors.background),
          ),
    fontFamily: monoFamily,
    fontFamilyFallback: monoFallback,
    fontSize: fontSize,
    minimumContrast: colors == null ? 3 : 1,
  );
}

/// 块状光标内字色对比度保护：光标色与终端背景对比度不足 3:1（如浅底配高亮琥珀光标）时，
/// 自动按光标亮度回退黑/白固定色，确保光标下字符清晰可读。
DynamicColor _cursorTextColor(Color cursor, Color background) {
  final l1 = cursor.computeLuminance();
  final l2 = background.computeLuminance();
  final hi = l1 > l2 ? l1 : l2;
  final lo = l1 > l2 ? l2 : l1;
  final ratio = (hi + 0.05) / (lo + 0.05);
  if (ratio >= 3.0) {
    return const DynamicColor.cellBackground();
  }
  return DynamicColor.fixed(l1 > 0.4 ? Colors.black : Colors.white);
}

/// 终端四周留的空，文字不贴屏幕边。程序铺了底色时这一圈会接着画它的底色，看着是一片，
/// 加上程序自己的缩进（grok 左边 2 到 5 列）显得空，所以只留一点。
const _termPadding = EdgeInsets.fromLTRB(4, 4, 4, 0);

/// 快捷键栏不算底部安全区的高度：40 的按键行。
const _keyBarHeight = 40.0;

/// grok 左右各自留的空白列数（46 列宽时实测）。
const _grokMargin = 2;

/// 会话终端的快捷键栏，和设置页共用顺序；不依赖终端内核，可单独预览和操作。
class TerminalKeyBar extends StatelessWidget {
  const TerminalKeyBar({
    super.key,
    required this.model,
    required this.onKey,
    required this.onCustom,
    required this.onImage,
    required this.onPaste,
    required this.keyboardUp,
    required this.onKeyboard,
    this.onQuickCommands,
    this.showQuickCommands = false,
    this.onSnippets,
    required this.onClear,
    this.onVoice,
    this.onSwitchToDraft,
    this.draftOpen = false,
    this.hasDraft = false,
    this.voicePending = false,
    this.voiceActive = false,
    this.showKeyboard = true,
  });

  final Future<void> Function(List<int> bytes) onKey;
  final VoidCallback? onQuickCommands;
  final bool showQuickCommands;
  final VoidCallback? onSnippets;
  final VoidCallback onClear;

  final PosseAppModel model;

  /// 键盘开关后面的键，按设置里排的顺序。
  List<BarKey> get keys => model.settings.barKeys;

  /// 常驻语音/草稿栏开启时隐藏工具栏里的「草稿 / 语音」键；普通 shell 终端隐藏快捷命令面板键；
  /// Agent 终端已将片段整合进 `/` 面板，隐藏重复的独立片段键；底层 barKeys 顺序原样保留。
  List<BarKey> get _visibleKeys => [
    for (final k in keys)
      if (!(model.settings.terminalDraftOpenByDefault &&
              k.builtin == 'voice') &&
          !(!showQuickCommands && k.builtin == quickCommandsKey) &&
          !(showQuickCommands && k.builtin == snippetsKey))
        k,
  ];
  final void Function(CustomKey key) onCustom;
  final VoidCallback? onImage;
  final VoidCallback? onPaste;
  final VoidCallback? onVoice;
  final VoidCallback? onSwitchToDraft;
  final bool draftOpen;
  final bool hasDraft;

  /// 收起时还有待重试的录音：键上用琥珀色圆点提醒，否则这段录音就看不见了。
  final bool voicePending;
  final bool voiceActive;
  final bool showKeyboard;
  final bool keyboardUp;
  final VoidCallback onKeyboard;

  Widget _iconKey(
    PosseColors c, {
    Key? key,
    ReiconData? icon,
    Widget? glyph,
    double size = 18,
    required String label,
    required VoidCallback? onTap,
  }) {
    return Semantics(
      button: true,
      label: label,
      child: Material(
        color: c.fill,
        borderRadius: BorderRadius.circular(Rd.button),
        child: InkWell(
          key: key,
          borderRadius: BorderRadius.circular(Rd.button),
          onTap: onTap,
          child: Container(
            constraints: const BoxConstraints(minWidth: 40),
            padding: glyph == null
                ? null
                : const EdgeInsets.symmetric(horizontal: 8),
            alignment: Alignment.center,
            child: glyph ?? ReiconView(icon!, size: size, color: c.text),
          ),
        ),
      ),
    );
  }

  Widget _textKey(PosseColors c, String label, VoidCallback onTap) {
    return Material(
      color: c.fill,
      borderRadius: BorderRadius.circular(Rd.button),
      child: InkWell(
        borderRadius: BorderRadius.circular(Rd.button),
        onTap: onTap,
        child: Container(
          constraints: const BoxConstraints(minWidth: 40),
          padding: const EdgeInsets.symmetric(horizontal: 10),
          alignment: Alignment.center,
          child: Text(
            label,
            maxLines: 1,
            style: TextStyle(
              fontSize: Fs.small,
              fontWeight: Fw.medium,
              color: c.text,
            ),
          ),
        ),
      ),
    );
  }

  Widget _barKey(BuildContext context, PosseColors c, BarKey key) {
    final custom = key.custom;
    if (custom != null) {
      return _textKey(c, custom.shown, () => onCustom(custom));
    }
    final term = key.termKey;
    if (term != null && term.id == sendNowLabel) {
      return _iconKey(
        c,
        glyph: SendNowGlyph(color: c.text),
        label: context.l10n.terminalSendNow,
        onTap: () => onKey(term.bytes),
      );
    }
    if (term != null && term.id == clearInputKey) {
      return _textKey(c, term.label(context.l10n), onClear);
    }
    if (term != null) {
      return _textKey(c, term.label(context.l10n), () => onKey(term.bytes));
    }
    if (key.builtin == quickCommandsKey) {
      return Semantics(
        button: true,
        label: context.l10n.quickCommandsOpenLabel,
        child: Material(
          color: c.fill,
          borderRadius: BorderRadius.circular(Rd.button),
          child: InkWell(
            key: const Key('terminal-key-commands'),
            borderRadius: BorderRadius.circular(Rd.button),
            onTap: onQuickCommands,
            child: Container(
              constraints: const BoxConstraints(minWidth: 40),
              padding: const EdgeInsets.symmetric(horizontal: 10),
              alignment: Alignment.center,
              child: Text(
                quickCommandsLabel,
                maxLines: 1,
                style: mono(
                  Fs.body,
                  color: c.text,
                ).copyWith(fontWeight: Fw.bold),
              ),
            ),
          ),
        ),
      );
    }
    if (key.builtin == snippetsKey) {
      return _iconKey(
        c,
        key: const Key('terminal-key-snippets'),
        icon: Reicons.snippets,
        size: Ic.medium,
        label: context.l10n.snippetsTitle,
        onTap: onSnippets,
      );
    }
    if (key.builtin == 'voice') {
      final lit = draftOpen || voiceActive;
      final marked = !draftOpen && (hasDraft || voicePending);
      return Semantics(
        button: true,
        label: marked
            ? context.l10n.terminalKeyVoiceHasDraft
            : context.l10n.terminalKeyVoice,
        child: Material(
          color: lit ? c.tint : c.fill,
          borderRadius: BorderRadius.circular(Rd.button),
          child: InkWell(
            key: const Key('terminal-key-voice'),
            borderRadius: BorderRadius.circular(Rd.button),
            onTap: onVoice,
            child: Stack(
              clipBehavior: Clip.none,
              children: [
                Container(
                  constraints: const BoxConstraints(minWidth: 40),
                  alignment: Alignment.center,
                  child: ReiconView(
                    Reicons.mic,
                    size: Ic.medium,
                    color: lit ? c.accent : c.text,
                  ),
                ),
                // 8 的实心点外描一圈顶栏底色，从键帽的淡底上抠出来，整屏看也认得出
                if (marked)
                  Positioned(
                    top: 2,
                    right: 2,
                    child: Container(
                      key: const Key('terminal-key-voice-dot'),
                      width: 12,
                      height: 12,
                      decoration: BoxDecoration(
                        color: voicePending ? c.honey : c.accent,
                        shape: BoxShape.circle,
                        border: Border.all(color: c.band, width: 2),
                      ),
                    ),
                  ),
              ],
            ),
          ),
        ),
      );
    }
    return key.builtin == 'image'
        ? _iconKey(
            c,
            icon: Reicons.attach,
            label: context.l10n.terminalSendFile,
            onTap: onImage,
          )
        : _iconKey(
            c,
            icon: Reicons.paste,
            size: _pasteIcon,
            label: context.l10n.commonPaste,
            onTap: onPaste,
          );
  }

  /// 键盘的图形扁（24 格里只占 14 高），和图片同为 18 时看着偏小，所以单独放大；
  /// 粘贴的图形本来就比图片高，只放大一点。
  static const _keyboardIcon = 21.0;
  static const _pasteIcon = 19.0;

  /// 键盘开关：弹着时放下来看输出，收着时点它弹出来打字。
  Widget _hideKeyboard(PosseColors c) {
    return Material(
      color: c.fill,
      borderRadius: BorderRadius.circular(Rd.button),
      child: InkWell(
        borderRadius: BorderRadius.circular(Rd.button),
        onTap: onKeyboard,
        child: SizedBox(
          width: 40,
          child: ReiconView(
            keyboardUp ? Reicons.keyboardHide : Reicons.keyboard,
            size: _keyboardIcon,
            color: c.text,
          ),
        ),
      ),
    );
  }

  /// 方案 2 进入 PTY 伴生态时，快捷键栏最左提供「✎」一键切回草稿栏（草稿有未发内容时带强调色圆点）。
  Widget _switchToDraftButton(BuildContext context, PosseColors c) {
    return Semantics(
      button: true,
      label: context.l10n.terminalSwitchToDraft,
      child: Material(
        color: c.fill,
        borderRadius: BorderRadius.circular(Rd.button),
        child: InkWell(
          key: const Key('terminal-switch-to-draft'),
          borderRadius: BorderRadius.circular(Rd.button),
          onTap: onSwitchToDraft,
          child: Stack(
            clipBehavior: Clip.none,
            children: [
              Container(
                constraints: const BoxConstraints(minWidth: 40),
                alignment: Alignment.center,
                child: ReiconView(Reicons.edit, size: Ic.medium, color: c.text),
              ),
              if (hasDraft || voicePending)
                Positioned(
                  top: 2,
                  right: 2,
                  child: Container(
                    key: const Key('terminal-switch-to-draft-dot'),
                    width: 10,
                    height: 10,
                    decoration: BoxDecoration(
                      color: voicePending ? c.honey : c.accent,
                      shape: BoxShape.circle,
                      border: Border.all(color: c.band, width: 2),
                    ),
                  ),
                ),
            ],
          ),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    // 设置改顺序时只刷新工具条，不重建终端视图。
    listenable: model,
    builder: (context, _) => _buildBar(context),
  );

  Widget _buildBar(BuildContext context) {
    final c = PosseColors.of(context);
    final shown = _visibleKeys;
    final hasHeader = onSwitchToDraft != null || showKeyboard;
    return Container(
      color: c.band,
      child: SafeArea(
        top: false,
        child: SizedBox(
          height: _keyBarHeight,
          child: ReorderableListView.builder(
            scrollDirection: Axis.horizontal,
            padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
            buildDefaultDragHandles: false,
            header: hasHeader
                ? Row(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      if (onSwitchToDraft != null) ...[
                        _switchToDraftButton(context, c),
                        const SizedBox(width: 6),
                      ],
                      if (showKeyboard) ...[
                        _hideKeyboard(c),
                        const SizedBox(width: 6),
                      ],
                    ],
                  )
                : null,
            itemCount: shown.length,
            onReorderItem: (from, to) {
              if (from == to) return;
              final moved = shown[from];
              final anchor = shown[to];
              final next = List.of(keys);
              next.remove(moved);
              final anchorIdx = next.indexOf(anchor);
              if (anchorIdx < 0) return;
              next.insert(from < to ? anchorIdx + 1 : anchorIdx, moved);
              model.updateSettings((s) => s.barKeys = next);
            },
            proxyDecorator: (child, _, _) => Material(
              color: c.raised,
              shadowColor: PosseColors.lift,
              elevation: 6,
              borderRadius: BorderRadius.circular(Rd.button),
              child: child,
            ),
            itemBuilder: (context, i) => ReorderableDelayedDragStartListener(
              key: ObjectKey(shown[i]),
              index: i,
              child: Padding(
                padding: i < shown.length - 1
                    ? const EdgeInsets.only(right: 6)
                    : EdgeInsets.zero,
                child: _barKey(context, c, shown[i]),
              ),
            ),
          ),
        ),
      ),
    );
  }
}
