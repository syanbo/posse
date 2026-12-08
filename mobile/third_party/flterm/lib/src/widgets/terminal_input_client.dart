import 'dart:async';

import 'package:flutter/services.dart';
import 'package:meta/meta.dart';

/// Flutter text input connection for terminal editing.
///
/// The terminal has no editable text buffer, so this client keeps a sentinel
/// editing value only to give platform IMEs an anchor for composing ranges.
/// It turns platform edits into terminal events: committed text, newlines,
/// deletions, and visible preedit text.
@internal
final class TerminalInputClient with DeltaTextInputClient {
  static final _newlinePattern = RegExp(r'\r\n|[\n\r]');
  static final _singleNewlinePattern = RegExp(r'^(?:\r\n|[\n\r])$');
  static const _newlineActionDedupeWindow = Duration(milliseconds: 100);
  static const _sentinel = TextEditingValue(
    selection: .collapsed(offset: 1),
    text: ' ',
  );

  int? _viewId;
  TextInputConnection? _connection;
  TextEditingValue _value = _sentinel;
  Brightness _keyboardAppearance = .dark;
  Timer? _newlineActionDedupeTimer;
  var _suppressNextNewlineDelta = false;
  var _suppressNextNewlineAction = false;
  _CommittedCompositionEdit _committedCompositionEdit = .none;
  var _hadVisiblePreeditText = false;

  VoidCallback? _onNewline;
  ValueChanged<int>? _onDelete;
  ValueChanged<String>? _onTextCommitted;
  ValueChanged<String>? _onPreeditChanged;
  ValueChanged<String>? _onPasted;

  @override
  AutofillScope? get currentAutofillScope => null;

  @override
  TextEditingValue get currentTextEditingValue => _value;

  /// Whether the platform owns a composing range, even when no visible
  /// preedit text should be rendered.
  bool get hasActiveComposition => _value.hasTerminalComposingRange;

  bool get isAttached => _connection != null;

  set keyboardAppearance(Brightness value) {
    if (_keyboardAppearance == value) return;
    _keyboardAppearance = value;
    _connection?.updateConfig(_configuration);
  }

  set onDelete(ValueChanged<int>? callback) => _onDelete = callback;

  set onNewline(VoidCallback? callback) => _onNewline = callback;

  set onPreeditChanged(ValueChanged<String>? callback) {
    _onPreeditChanged = callback;
  }

  set onTextCommitted(ValueChanged<String>? callback) {
    _onTextCommitted = callback;
  }

  /// Posse：一次插进来好几个字又带换行的（系统菜单粘贴、听写）交给它当粘贴，不拆成字和回车。
  set onPasted(ValueChanged<String>? callback) => _onPasted = callback;

  /// Replaces an active connection because platform text input is view-bound.
  set viewId(int value) {
    if (_viewId == value) return;
    final wasAttached = _connection != null;
    if (wasAttached) _closeConnection();
    _viewId = value;
    if (wasAttached) _openConnection();
  }

  TextInputConfiguration get _configuration {
    final viewId = _viewId;
    if (viewId == null) {
      throw StateError(
        'Text input requires an owning Flutter view before attachment.',
      );
    }
    return TextInputConfiguration(
      viewId: viewId,
      autocorrect: false,
      inputType: .multiline,
      // Posse：键盘右下角写"发送"：终端里回车就是把这一行交给程序
      inputAction: .send,
      smartDashesType: .disabled,
      smartQuotesType: .disabled,
      enableDeltaModel: true,
      // Posse：不可设为 false：Flutter Android 引擎（TextInputPlugin）见 enableSuggestions == false
      // 会加上 TYPE_TEXT_VARIATION_VISIBLE_PASSWORD，导致华为等系统将终端识别为密码框，
      // 强制拉起安全键盘（com.huawei.secime）锁死英文并触发防截屏。
      // iOS 仍保留 autocorrect: false 以避免英文终端命令被系统自动更正破坏（中文长输入走底部草稿栏）。
      enableSuggestions: true,
      enableInlinePrediction: false,
      enableInteractiveSelection: false,
      enableIMEPersonalizedLearning: false,
      keyboardAppearance: _keyboardAppearance,
    );
  }

  void attach({Brightness keyboardAppearance = .dark}) {
    _closeConnection();
    _keyboardAppearance = keyboardAppearance;
    _openConnection();
  }

  @override
  void connectionClosed() {
    _connection = null;
    _resetInputState();
  }

  /// Lets one plain desktop Backspace/Delete reach the platform IME after a
  /// candidate commit, while arming suppression for the matching edit delta.
  bool consumeCommittedCompositionEdit() {
    if (_committedCompositionEdit != .pending) return false;
    _committedCompositionEdit = .suppressNextDeletionDelta;
    return true;
  }

  void detach() => _closeConnection();

  /// Posse：取出当前未提交的组合态文本、清空预编辑并复位平台哨兵，供快捷键栏（如 Tab/Enter）
  /// 先提交再发功能键，避免未提交预编辑被绕过导致乱序或残影。
  String takeComposition() {
    if (!hasActiveComposition && !_hadVisiblePreeditText) return '';
    final text = _value.terminalCommittedText;
    _clearCommittedCompositionEdit();
    _hadVisiblePreeditText = false;
    _onPreeditChanged?.call('');
    _resetBuffer();
    return text;
  }

  /// Posse：丢弃当前未提交的组合态文本并复位平台哨兵，供 Ctrl+C / 清空 / Exit 等中断操作调用。
  void discardComposition() {
    if (!hasActiveComposition && !_hadVisiblePreeditText) return;
    _clearCommittedCompositionEdit();
    _hadVisiblePreeditText = false;
    _onPreeditChanged?.call('');
    _resetBuffer();
  }

  @override
  void didChangeInputControl(TextInputControl? _, TextInputControl? _) {}

  void ensureAttached({Brightness keyboardAppearance = Brightness.dark}) {
    _keyboardAppearance = keyboardAppearance;
    final connection = _connection;
    if (connection == null) return _openConnection();
    connection.updateConfig(_configuration);
  }

  void hide() => _closeConnection();

  @override
  void insertContent(KeyboardInsertedContent content) {}

  @override
  void insertTextPlaceholder(Size size) {}

  @override
  bool onFocusReceived() => false;

  @override
  void performAction(TextInputAction action) {
    // Posse：右下角是"发送"时 iOS 不插入换行，只回调 send，同样当回车
    if (action != .newline && action != .send) return;
    if (_suppressNextNewlineAction) {
      _clearNewlineActionSuppression();
      return;
    }
    _onNewline?.call();
    _suppressNextNewlineDeltaSoon();
  }

  @override
  void performPrivateCommand(String action, Map<String, dynamic> data) {}

  @override
  void performSelector(String selectorName) {}

  @override
  void removeTextPlaceholder() {}

  void show() {
    ensureAttached(keyboardAppearance: _keyboardAppearance);
    _connection?.show();
  }

  @override
  void showAutocorrectionPromptRect(int start, int end) {}

  @override
  void showToolbar() {}

  @override
  void updateEditingValue(TextEditingValue value) {
    final expireSuppressionAfterUpdate =
        _committedCompositionEdit == .suppressNextDeletionDelta;
    _value = value;
    _processEditingValue(value);
    if (expireSuppressionAfterUpdate &&
        _committedCompositionEdit == .suppressNextDeletionDelta) {
      _clearCommittedCompositionEdit();
    }
  }

  @override
  void updateEditingValueWithDeltas(List<TextEditingDelta> deltas) {
    final expireSuppressionAfterBatch =
        _committedCompositionEdit == .suppressNextDeletionDelta;
    var fromCompositionInBatch = _hadVisiblePreeditText || hasActiveComposition;
    for (final delta in deltas) {
      _value = delta.apply(_value);
      _processDelta(delta, fromCompositionInBatch: fromCompositionInBatch);
      fromCompositionInBatch = fromCompositionInBatch || _hadVisiblePreeditText;
    }
    // Posse: 整批 delta 结束后若不在组合态且哨兵被删空或光标偏离（如删除完组合串、光标移到 0），
    // 统一复位哨兵，避免后续 deleteSurroundingText 无字符可删，同时不破坏同批后续 delta 的 apply。
    // 只校验文本与选区偏移，避免因 affinity/collapsed composing 差异与平台来回 ping-pong。
    if (!hasActiveComposition && !_hadVisiblePreeditText && !_isSentinelAligned) {
      _resetBuffer();
    }
    if (expireSuppressionAfterBatch &&
        _committedCompositionEdit == .suppressNextDeletionDelta) {
      _clearCommittedCompositionEdit();
    }
  }

  @override
  void updateFloatingCursor(RawFloatingCursorPoint point) {}

  /// Anchors native composing and candidate UI to the terminal cursor cell.
  void updateGeometry({
    required Size editableSize,
    required Matrix4 transform,
    required Rect caretRect,
    required Rect composingRect,
  }) {
    final connection = _connection;
    if (connection == null) return;
    connection
      ..setEditableSizeAndTransform(editableSize, transform)
      ..setCaretRect(caretRect)
      ..setComposingRect(composingRect);
  }

  void _armNewlineActionDedupeTimer() {
    _newlineActionDedupeTimer?.cancel();
    _newlineActionDedupeTimer = Timer(
      _newlineActionDedupeWindow,
      _clearNewlineActionSuppression,
    );
  }

  void _clearCommittedCompositionEdit() {
    _committedCompositionEdit = .none;
  }

  void _clearNewlineActionSuppression() {
    _newlineActionDedupeTimer?.cancel();
    _newlineActionDedupeTimer = null;
    _suppressNextNewlineDelta = false;
    _suppressNextNewlineAction = false;
  }

  void _closeConnection() {
    _connection?.close();
    _connection = null;
    _resetInputState();
  }

  void _commitEndedCompositionFromValue() {
    final committed = _value.terminalCommittedText;
    if (committed.isEmpty) {
      _clearCommittedCompositionEdit();
      return;
    }
    _commitInputText(committed, fromComposition: true);
  }

  void _commitInputText(String text, {required bool fromComposition}) {
    _commitText(text);
    _committedCompositionEdit =
        text.isNotEmpty && (fromComposition || text.isImeLikeCommit)
        ? .pending
        : .none;
    _resetBuffer();
  }

  void _commitText(String text) {
    final singleNewline = _singleNewlinePattern.hasMatch(text);
    if (singleNewline && _suppressNextNewlineDelta) {
      _clearNewlineActionSuppression();
      return;
    }

    // Posse：拆开时每个换行都是回车，粘贴的最后一个换行把整段直接发出去
    final pasted = _onPasted;
    if (pasted != null && !singleNewline && _newlinePattern.hasMatch(text)) {
      pasted(text);
      return;
    }

    var offset = 0;
    for (final match in _newlinePattern.allMatches(text)) {
      final chunk = text.substring(offset, match.start);
      if (chunk.isNotEmpty) _onTextCommitted?.call(chunk);
      _onNewline?.call();
      offset = match.end;
    }

    final tail = text.substring(offset);
    if (tail.isNotEmpty) _onTextCommitted?.call(tail);
    if (singleNewline) _suppressNextNewlineActionSoon();
  }

  void _openConnection() {
    final connection = TextInput.attach(this, _configuration);
    _connection = connection;
    _value = _sentinel;
    connection.setEditingState(_value);
  }

  void _processDelta(
    TextEditingDelta delta, {
    required bool fromCompositionInBatch,
  }) {
    final preeditText = _value.terminalComposingText;
    final hasActiveComposition = _value.hasTerminalComposingRange;
    final hasVisiblePreeditText = preeditText.isNotEmpty;
    var committedFromDelta = false;
    final String? committedText = _hadVisiblePreeditText
        // Posse：从可见组合态退出时，Flutter 对同前缀补全（如 'gi' -> 'github' 或 'hello' -> 'hello '）
        // 或局部替换会发增量 Insertion/Replacement；必须由下方 _commitEndedCompositionFromValue()
        // 提交应用 delta 后的完整 _value.terminalCommittedText，避免吞掉组合前缀。
        ? null
        : switch (delta) {
            TextEditingDeltaInsertion(:final textInserted)
                when !hasActiveComposition =>
              textInserted,
            TextEditingDeltaReplacement(:final replacementText)
                when !hasActiveComposition =>
              replacementText,
            _ => null,
          };

    if (committedText != null) {
      _commitInputText(committedText, fromComposition: fromCompositionInBatch);
      committedFromDelta = true;
    } else if (delta is TextEditingDeltaDeletion &&
        !hasActiveComposition &&
        !_hadVisiblePreeditText) {
      // After an IME candidate commit, desktop IMEs may report the first
      // plain delete through both the raw key path and the text-input delta
      // path. The controller forwards that key to the platform once, and this
      // client drops only the matching deletion delta.
      if (_committedCompositionEdit == .suppressNextDeletionDelta) {
        _clearCommittedCompositionEdit();
        _resetBuffer();
        return;
      }
      final count = delta.deletedRange.end - delta.deletedRange.start;
      _onDelete?.call(count);
      _clearCommittedCompositionEdit();
      _resetBuffer();
    }

    if (hasVisiblePreeditText) {
      _clearCommittedCompositionEdit();
      _onPreeditChanged?.call(preeditText);
    } else if (_hadVisiblePreeditText) {
      if (!committedFromDelta) _commitEndedCompositionFromValue();
      _onPreeditChanged?.call('');
    }

    _hadVisiblePreeditText = hasVisiblePreeditText;
  }

  void _processEditingValue(TextEditingValue value) {
    final preeditText = value.terminalComposingText;
    if (preeditText.isNotEmpty) {
      _clearCommittedCompositionEdit();
      _onPreeditChanged?.call(preeditText);
      _hadVisiblePreeditText = true;
      return;
    }

    final hadVisiblePreeditText = _hadVisiblePreeditText;
    if (hadVisiblePreeditText) _commitEndedCompositionFromValue();
    if (hadVisiblePreeditText) _onPreeditChanged?.call('');
    _hadVisiblePreeditText = false;
    if (hadVisiblePreeditText) return;

    final committed = value.terminalCommittedText;
    if (committed.isNotEmpty) {
      _commitInputText(committed, fromComposition: false);
    }
  }

  bool get _isSentinelAligned =>
      _value.text == _sentinel.text &&
      _value.selection.baseOffset == _sentinel.selection.baseOffset &&
      _value.selection.extentOffset == _sentinel.selection.extentOffset;

  void _resetBuffer() {
    _value = _sentinel;
    final connection = _connection;
    if (connection != null && connection.attached) {
      connection.setEditingState(_value);
    }
  }

  void _resetInputState() {
    final hadVisiblePreeditText =
        _hadVisiblePreeditText || _value.terminalComposingText.isNotEmpty;
    _value = _sentinel;
    _clearNewlineActionSuppression();
    _clearCommittedCompositionEdit();
    _hadVisiblePreeditText = false;
    if (hadVisiblePreeditText) _onPreeditChanged?.call('');
  }

  void _suppressNextNewlineActionSoon() {
    _suppressNextNewlineAction = true;
    _armNewlineActionDedupeTimer();
  }

  void _suppressNextNewlineDeltaSoon() {
    _suppressNextNewlineDelta = true;
    _armNewlineActionDedupeTimer();
  }
}

enum _CommittedCompositionEdit { none, pending, suppressNextDeletionDelta }

/// Extracts terminal-owned text from Flutter's sentinel editing value.
extension _TerminalEditingValue on TextEditingValue {
  bool get hasTerminalComposingRange {
    final composing = this.composing;
    return composing.isValid &&
        !composing.isCollapsed &&
        composing.start >= 0 &&
        composing.end <= text.length;
  }

  String get terminalCommittedText =>
      _withoutTerminalInputSentinel(0, text.length);

  String get terminalComposingText {
    if (!hasTerminalComposingRange) return '';
    final composing = this.composing;
    return _withoutTerminalInputSentinel(composing.start, composing.end);
  }

  String _withoutTerminalInputSentinel(int start, int end) {
    var contentStart = start;
    if (start == 0 &&
        end > 0 &&
        text.startsWith(TerminalInputClient._sentinel.text)) {
      contentStart = TerminalInputClient._sentinel.text.length;
    }
    if (contentStart >= end) return '';
    return text.substring(contentStart, end);
  }
}

extension _TerminalInputString on String {
  bool get isImeLikeCommit => codeUnits.any((codeUnit) => codeUnit > 0x7f);
}
