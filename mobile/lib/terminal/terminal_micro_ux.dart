import 'dart:async';
import 'dart:math' as math;
import 'dart:ui' show Offset;

import '../ui/widgets.dart' show AgentState;

/// 点击终端网格后的键盘决策：命中光标行 ±[radius] 热区才拉起键盘；
/// 点热区外时若键盘已弹起可顺手收起，否则忽略以防刷屏/阅读误触。
enum TerminalTapDecision { showKeyboard, dismissKeyboard, ignore }

/// 移动端单手防误弹键盘热区半径（光标行上下各 2 行）。
const terminalTapHotzoneRadius = 2;

/// 回车发送后无新输入的软键盘自动收起时长。
const terminalAutoHideKeyboardDelay = Duration(seconds: 15);

/// 输入停顿后行尾自适应微按钮从 Esc 切回 Enter 的延时。
const inlineActionIdleDelay = Duration(milliseconds: 800);

TerminalTapDecision decideTerminalTap({
  required int tapRow,
  required int anchorRow,
  required bool keyboardUp,
  int radius = terminalTapHotzoneRadius,
  bool dismissOutsideWhenKeyboardUp = true,
}) {
  if ((tapRow - anchorRow).abs() <= radius) {
    return TerminalTapDecision.showKeyboard;
  }
  if (keyboardUp && dismissOutsideWhenKeyboardUp) {
    return TerminalTapDecision.dismissKeyboard;
  }
  return TerminalTapDecision.ignore;
}

/// 方案 2（智能焦点伴生）底栏可见性计算：
/// - 常驻草稿模式下：平时与焦在草稿栏只留单行草稿栏（省出 40px 终端高度）；
///   点终端热区直输 PTY 且键盘弹起时自动切换为快捷键栏伴生键盘；
///   平时也可点草稿栏最左「⌘」临时拉出快捷键栏。
/// - 折叠草稿模式下（用户主动关掉常驻草稿）：保持原有快捷键栏常驻、草稿按需展开。
class TerminalDockState {
  const TerminalDockState({
    required this.showDraft,
    required this.showKeyBar,
    required this.showSwitchToDraft,
    required this.showExpandKeysInDraft,
  });

  final bool showDraft;
  final bool showKeyBar;

  /// 在快捷键栏最左侧显示「✎」切回草稿栏（方案 2 进入 PTY 伴生态时）。
  final bool showSwitchToDraft;

  /// 在草稿栏最左侧显示「⌘」临时拉出/收起快捷键栏（方案 2 常驻草稿态时）。
  final bool showExpandKeysInDraft;
}

TerminalDockState resolveTerminalDock({
  required bool draftPinned,
  required bool draftOpen,
  required bool keyboardUp,
  required bool terminalFocused,
  required bool manualKeyBarOpen,
}) {
  if (!draftPinned) {
    return TerminalDockState(
      showDraft: draftOpen,
      showKeyBar: true,
      showSwitchToDraft: false,
      showExpandKeysInDraft: false,
    );
  }
  if (keyboardUp && terminalFocused) {
    return const TerminalDockState(
      showDraft: false,
      showKeyBar: true,
      showSwitchToDraft: true,
      showExpandKeysInDraft: false,
    );
  }
  return TerminalDockState(
    showDraft: true,
    showKeyBar: manualKeyBarOpen,
    showSwitchToDraft: false,
    showExpandKeysInDraft: true,
  );
}

/// 光标行尾自适应微按钮状态。
enum InlineActionKind { esc, enter }

/// 终端输入行锚点追踪器（跨全 Agent 根本解）：
/// - AI Agent（Codex / Antigravity / Claude Code / OpenCode / Grok）在 `working` 态高频重绘
///   spinner、流光动画、流式输出与状态栏时，PTY 光标被 TUI 当作画笔到处移动并伴随 `\x1b[?25l` 隐藏。
/// - 本追踪器仅在 AI Agent 的空闲/等待态自动学习「输入框距内容底边行数」偏移 [offsetFromBottom]
///   （不同 Agent、字号、折行自适应，无需硬编码），并在进入 `working` 态后屏蔽绘制光标跳动，
///   改按 `lastInkRow - offsetFromBottom` 锁定输入框行（流式输出增减行时同步平滑跟随）；
/// - 切 Agent（含 Shell → Agent）、终端尺寸/快照复位或多行输入发送（偏移 > 3）时自动失效旧偏移，
///   退出 `working` 态不重放工作期脏画笔光标，非 `working` 态与普通 Shell 保持稳态防抖。
class TerminalCursorAnchorTracker {
  TerminalCursorAnchorTracker({
    required this.onAnchorRow,
    this.visibleDelay = const Duration(milliseconds: 120),
    this.hiddenDelay = const Duration(milliseconds: 280),
    this.workingLearnDelay = const Duration(milliseconds: 180),
  });

  final void Function(int row) onAnchorRow;
  final Duration visibleDelay;
  final Duration hiddenDelay;
  final Duration workingLearnDelay;

  static const _defaultAgentOffsetFromBottom = 2;
  static const _maxSingleLineStatusOffset = 3;
  static const _maxLearnedOffset = 6;

  Timer? _timer;
  String _agent = '';
  var _working = false;
  var _hasContentRows = false;
  var _lastInkRow = 0;

  var _hasLearnedOffset = false;
  var _offsetFromBottom = 0;

  int? _emittedRow;
  var _hasSeenVisible = false;
  int? _latestRawRow;
  var _latestRawVisible = false;

  bool get _isAgent => _agent.isNotEmpty;
  int? get anchorRow => _emittedRow;
  int get offsetFromBottom => _effectiveOffset;

  bool get _lockToBottomOffset => _isAgent && _working;

  int get _effectiveOffset => _hasLearnedOffset
      ? _offsetFromBottom
      : (_isAgent ? _defaultAgentOffsetFromBottom : 0);

  int _workingAnchorRow() {
    if (!_hasContentRows) {
      return _emittedRow ?? _latestRawRow ?? 0;
    }
    return (_lastInkRow - _effectiveOffset).clamp(0, _lastInkRow);
  }

  /// 终端列宽变化、切布局或收到整屏快照复位时，清空先前学到的底部偏移以重新适应新折行高度。
  void invalidateLearnedOffset() {
    _hasLearnedOffset = false;
    if (_lockToBottomOffset) _cancelTimer();
  }

  void updateMode({required String? agent, required bool working}) {
    final normalized = agent ?? '';
    final agentChanged = normalized != _agent;
    final wasLocked = _lockToBottomOffset;
    if (!agentChanged && _working == working) return;

    if (agentChanged) {
      _agent = normalized;
      _hasLearnedOffset = false;
      _offsetFromBottom = 0;
      _cancelTimer();
    }
    _working = working;
    final nowLocked = _lockToBottomOffset;

    if (nowLocked && !wasLocked) {
      // 多行输入发送后输入框通常会缩回单行：若此前学到偏移超过常规状态栏高度（> 3），
      // 清除旧偏移并在新工作态回退默认安全偏移并允许稳定光标重新校准。
      if (_hasLearnedOffset && _offsetFromBottom > _maxSingleLineStatusOffset) {
        _hasLearnedOffset = false;
      }
      _cancelTimer();
      if (_hasContentRows) {
        _emit(_workingAnchorRow());
      }
      return;
    }
    if (!nowLocked && wasLocked) {
      // 退出工作态时绝不直接重放工作期脏画笔光标（避免跳到思考区/工具行）；
      // 等待退出工作态后的真实新光标或快照刷新对齐。仅当工作末期处于持续隐藏态且
      // 渲染层可能因值相同去重不重发时，挂一个保守的 hiddenDelay 回退末行定时器。
      _cancelTimer();
      if (!_latestRawVisible && _hasContentRows && _emittedRow != _lastInkRow) {
        _timer = Timer(hiddenDelay, () {
          _timer = null;
          if (_lockToBottomOffset || !_hasContentRows) return;
          _emit(_lastInkRow);
        });
      }
    }
  }

  void updateContentRows(int rows) {
    final hadRows = _hasContentRows;
    final nextLast = rows > 0 ? rows - 1 : 0;
    _hasContentRows = rows > 0;
    final changed = !hadRows || nextLast != _lastInkRow;
    if (!changed && !_lockToBottomOffset) return;
    _lastInkRow = nextLast;
    if (_lockToBottomOffset) {
      // 行数变动期间取消尚未到期的进页校准定时器，防止流式输出增长把过期偏移固化。
      if (changed && !_hasLearnedOffset) _cancelTimer();
      _emit(_hasContentRows ? _workingAnchorRow() : 0);
    } else if (!_hasContentRows && _emittedRow != null && _emittedRow != 0) {
      _cancelTimer();
      _emit(0);
    }
  }

  void updateCursor(int row, {required bool cursorVisible}) {
    _latestRawRow = row;
    _latestRawVisible = cursorVisible;

    if (_lockToBottomOffset) {
      // 工作态下屏蔽画笔光标乱跳；若进页即处于工作态尚未学到偏移，仅在光标于底部输入区
      // （距底 1..5 行；故意排除 0 以免把重绘状态栏末行的假阳性光标误学为 0）稳定停留满
      // workingLearnDelay 且行数未变时学习一次。
      if (!_hasLearnedOffset && _hasContentRows && cursorVisible) {
        final candidateOffset = _lastInkRow - row;
        if (candidateOffset >= 1 && candidateOffset <= 5) {
          _cancelTimer();
          _timer = Timer(workingLearnDelay, () {
            _timer = null;
            if (!_lockToBottomOffset ||
                _hasLearnedOffset ||
                !_hasContentRows ||
                !_latestRawVisible ||
                _latestRawRow == null ||
                (_lastInkRow - _latestRawRow!) != candidateOffset) {
              return;
            }
            _offsetFromBottom = candidateOffset;
            _hasLearnedOffset = true;
            _emit(_workingAnchorRow());
          });
          return;
        }
      }
      _cancelTimer();
      if (_emittedRow == null && _hasContentRows) {
        _emit(_workingAnchorRow());
      }
      return;
    }

    if (_emittedRow == null) {
      _commitIdle(row, cursorVisible: cursorVisible);
      return;
    }
    if (cursorVisible && !_hasSeenVisible) {
      _commitIdle(row, cursorVisible: true);
      return;
    }
    if (row == _emittedRow) {
      if (cursorVisible) {
        _hasSeenVisible = true;
        _learnOffset(row);
      }
      _cancelTimer();
      return;
    }
    _cancelTimer();
    final delay = cursorVisible ? visibleDelay : hiddenDelay;
    _timer = Timer(delay, () {
      _timer = null;
      if (_lockToBottomOffset) return;
      _commitIdle(row, cursorVisible: cursorVisible);
    });
  }

  void _commitIdle(int row, {required bool cursorVisible}) {
    _cancelTimer();
    if (cursorVisible) {
      _hasSeenVisible = true;
      _learnOffset(row);
    }
    _emit(row);
  }

  void _learnOffset(int visibleRow) {
    // 仅在 AI Agent 下学习状态栏偏移，避免普通 Shell 把 offset=0 固化给后续启动的 Agent。
    if (!_isAgent || !_hasContentRows || visibleRow > _lastInkRow) return;
    final offset = _lastInkRow - visibleRow;
    if (offset >= 0 && offset <= _maxLearnedOffset) {
      _offsetFromBottom = offset;
      _hasLearnedOffset = true;
    }
  }

  void _emit(int row) {
    if (_emittedRow == row) return;
    _emittedRow = row;
    onAnchorRow(row);
  }

  void _cancelTimer() {
    _timer?.cancel();
    _timer = null;
  }

  void dispose() => _cancelTimer();
}

InlineActionKind resolveInlineActionKind({
  required AgentState agentState,
  required bool typingActive,
}) {
  if (agentState == AgentState.working || typingActive) {
    return InlineActionKind.esc;
  }
  return InlineActionKind.enter;
}

/// 智能显隐：首帧绘制完成、贴底且（键盘收起或 Agent 工作中）才浮现，
/// 避免加载态、回滚历史或键盘弹起空闲时误触。
bool shouldShowInlineAction({
  required bool keyboardUp,
  required AgentState agentState,
  required bool ended,
  required bool hasSelection,
  bool painted = true,
  bool atBottom = true,
}) {
  if (!painted || !atBottom || ended || hasSelection) return false;
  return !keyboardUp || agentState == AgentState.working;
}

/// 上下文 7 键快捷键弧环的一颗键。
class RadialShortcutKey {
  const RadialShortcutKey({
    required this.keyLabel,
    required this.bytes,
    required this.hintId,
    this.isPrimaryAxis = false,
  });

  final String keyLabel;
  final List<int> bytes;

  /// 多语言提示标识（由 UI 层映射到 AppLocalizations）。
  final String hintId;

  /// 中轴固定键（第 4 项 ⇧Tab、第 5 项 ^C），视觉描边高亮便于肌肉记忆。
  final bool isPrimaryAxis;
}

/// 按前台 Agent 返回对应的 7 键上下文快捷键环（自上而下排布，中轴固定 ⇧Tab 与 ^C）。
List<RadialShortcutKey> radialShortcutsForAgent(String? agent) {
  return switch (agent) {
    'claude' => const [
      RadialShortcutKey(keyLabel: '^T', bytes: [0x14], hintId: 'tasks'),
      RadialShortcutKey(keyLabel: '^O', bytes: [0x0f], hintId: 'expand'),
      RadialShortcutKey(
        keyLabel: '⚡',
        bytes: [0x18, 0x13],
        hintId: 'sendNow',
      ),
      RadialShortcutKey(
        keyLabel: '⇧Tab',
        bytes: [0x1b, 0x5b, 0x5a],
        hintId: 'mode',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(
        keyLabel: '^C',
        bytes: [0x03],
        hintId: 'interrupt',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(keyLabel: '^R', bytes: [0x12], hintId: 'search'),
      RadialShortcutKey(
        keyLabel: 'Esc²',
        bytes: [0x1b, 0x1b],
        hintId: 'rewind',
      ),
    ],
    'codex' => const [
      RadialShortcutKey(keyLabel: '^T', bytes: [0x14], hintId: 'transcript'),
      RadialShortcutKey(keyLabel: '^R', bytes: [0x12], hintId: 'search'),
      RadialShortcutKey(
        keyLabel: 'Esc²',
        bytes: [0x1b, 0x1b],
        hintId: 'rewind',
      ),
      RadialShortcutKey(
        keyLabel: '⇧Tab',
        bytes: [0x1b, 0x5b, 0x5a],
        hintId: 'plan',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(
        keyLabel: '^C',
        bytes: [0x03],
        hintId: 'interrupt',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(
        keyLabel: '⇧←',
        bytes: [0x1b, 0x5b, 0x31, 0x3b, 0x32, 0x44],
        hintId: 'prevOption',
      ),
      RadialShortcutKey(
        keyLabel: '⇧→',
        bytes: [0x1b, 0x5b, 0x31, 0x3b, 0x32, 0x43],
        hintId: 'nextOption',
      ),
    ],
    'antigravity' => const [
      RadialShortcutKey(keyLabel: '^O', bytes: [0x0f], hintId: 'expand'),
      RadialShortcutKey(keyLabel: '^R', bytes: [0x12], hintId: 'search'),
      RadialShortcutKey(
        keyLabel: 'Esc²',
        bytes: [0x1b, 0x1b],
        hintId: 'rewind',
      ),
      RadialShortcutKey(
        keyLabel: '⇧Tab',
        bytes: [0x1b, 0x5b, 0x5a],
        hintId: 'mode',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(
        keyLabel: '^C',
        bytes: [0x03],
        hintId: 'interrupt',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(keyLabel: '^K', bytes: [0x0b], hintId: 'answer'),
      RadialShortcutKey(
        keyLabel: '⌥J',
        bytes: [0x1b, 0x6a],
        hintId: 'subagent',
      ),
    ],
    'grok' => const [
      RadialShortcutKey(keyLabel: '^T', bytes: [0x14], hintId: 'expand'),
      RadialShortcutKey(keyLabel: '^P', bytes: [0x10], hintId: 'prompt'),
      RadialShortcutKey(
        keyLabel: 'Esc²',
        bytes: [0x1b, 0x1b],
        hintId: 'rewind',
      ),
      RadialShortcutKey(
        keyLabel: '⇧Tab',
        bytes: [0x1b, 0x5b, 0x5a],
        hintId: 'mode',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(
        keyLabel: '^C',
        bytes: [0x03],
        hintId: 'interrupt',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(keyLabel: '^R', bytes: [0x12], hintId: 'search'),
      RadialShortcutKey(keyLabel: '^L', bytes: [0x0c], hintId: 'clear'),
    ],
    'opencode' => const [
      RadialShortcutKey(keyLabel: '^P', bytes: [0x10], hintId: 'commands'),
      RadialShortcutKey(keyLabel: '^T', bytes: [0x14], hintId: 'timeline'),
      RadialShortcutKey(
        keyLabel: 'Esc²',
        bytes: [0x1b, 0x1b],
        hintId: 'rewind',
      ),
      RadialShortcutKey(
        keyLabel: '⇧Tab',
        bytes: [0x1b, 0x5b, 0x5a],
        hintId: 'mode',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(
        keyLabel: '^C',
        bytes: [0x03],
        hintId: 'interrupt',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(
        keyLabel: 'F2',
        bytes: [0x1b, 0x4f, 0x51],
        hintId: 'model',
      ),
      RadialShortcutKey(keyLabel: '^O', bytes: [0x0f], hintId: 'sessions'),
    ],
    _ => const [
      RadialShortcutKey(keyLabel: 'Tab', bytes: [0x09], hintId: 'complete'),
      RadialShortcutKey(keyLabel: '^A', bytes: [0x01], hintId: 'lineStart'),
      RadialShortcutKey(keyLabel: '^E', bytes: [0x05], hintId: 'lineEnd'),
      RadialShortcutKey(
        keyLabel: '^R',
        bytes: [0x12],
        hintId: 'search',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(
        keyLabel: '^C',
        bytes: [0x03],
        hintId: 'interrupt',
        isPrimaryAxis: true,
      ),
      RadialShortcutKey(keyLabel: '^D', bytes: [0x04], hintId: 'eof'),
      RadialShortcutKey(keyLabel: '^L', bytes: [0x0c], hintId: 'clear'),
    ],
  };
}

/// 弧环中心防误触取消半径：拇指滑回圆心内松手不发任何键，防止误杀 Agent。
const radialCancelRadius = 34.0;

/// 7 键弧环扇形展开半径（与 168° 弧角配合，保证 7 颗键帽互不重叠）。
const radialRingRadius = 138.0;

/// 小幽灵手柄默认抬离底栏的垂直高度：越过 CLI 底部输入区与光标行尾微按钮，
/// 并与 7 键弧环展开时的底部安全圆心高度自然对齐，减少避让与跳位。
const ghostHandleDefaultAboveDock = 148.0;

/// 计算小幽灵手柄距 body 底部的偏移量：
/// - 竖屏常规高度下停在底栏上方 [ghostHandleDefaultAboveDock]，避开底部输入区、状态栏与行尾微按钮；
/// - 弹键盘或横屏导致 [visibleHeight] 变矮时按比例收敛并保留顶部余量，防止顶出可视区。
double resolveGhostBottomOffset({
  required double dockTop,
  required double visibleHeight,
  double handleSize = 40.0,
}) {
  // 极矮视口（visibleHeight < handleSize + 16）收敛下限至可见区剩余高度，保证手柄不顶出 body 顶部。
  final floorAbove = math.min(16.0, math.max(0.0, visibleHeight - handleSize));
  final maxAbove = math.max(floorAbove, visibleHeight - handleSize - 24.0);
  final proportional = math.max(
    floorAbove,
    (visibleHeight - handleSize) * 0.42,
  );
  final above = math.min(ghostHandleDefaultAboveDock, proportional);
  return dockTop + above.clamp(floorAbove, maxAbove);
}

/// 计算第 [index] 颗键相对圆心的偏移坐标（索引 0 在上方、索引 count-1 在下方，向屏幕内侧展开）。
Offset radialKeyOffset({
  required int index,
  required int count,
  required bool onRightEdge,
  double radius = radialRingRadius,
}) {
  final t = count <= 1 ? 0.5 : index / (count - 1);
  // 屏幕坐标 y 向下为正：-84°（上方）到 +84°（下方）；右缘镜像到左侧（180° ± 84°）。
  final deg = onRightEdge ? (264.0 - 168.0 * t) : (-84.0 + 168.0 * t);
  final rad = deg * math.pi / 180.0;
  return Offset(math.cos(rad) * radius, math.sin(rad) * radius);
}

/// 弧环外圈甩出取消阈值：手指大幅滑离弧环外圈松手同样取消，避免误发最近扇区。
const radialOuterCancelExtra = 72.0;

/// 根据相对圆心的指针偏移 [delta] 算出命中的扇区索引；在中心安全区或外圈取消区返回 -1（松手取消）。
int hitTestRadialRing({
  required Offset delta,
  required int count,
  required bool onRightEdge,
  double cancelRadius = radialCancelRadius,
  double ringRadius = radialRingRadius,
  double outerCancelExtra = radialOuterCancelExtra,
}) {
  if (count <= 0) return -1;
  final dist = delta.distance;
  if (dist < cancelRadius || dist > ringRadius + outerCancelExtra) return -1;
  var best = -1;
  var bestDist = double.infinity;
  for (var i = 0; i < count; i++) {
    final pos = radialKeyOffset(
      index: i,
      count: count,
      onRightEdge: onRightEdge,
      radius: ringRadius,
    );
    final d = (delta - pos).distance;
    if (d < bestDist) {
      bestDist = d;
      best = i;
    }
  }
  return best;
}
