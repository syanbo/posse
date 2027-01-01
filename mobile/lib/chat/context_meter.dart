import 'dart:async';

import 'package:flutter/material.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/theme.dart';
import '../usage/usage.dart';
import '../workspace/models.dart';
import 'dock_widgets.dart';
import 'models.dart';
import 'send.dart';
import 'transcript.dart' show chatWho;

/// 读最后一次请求的上下文：Claude/Codex 是百分比，Antigravity 是 token 数，没有读数时为空。
typedef ContextReader = Future<int?> Function(SessionTab tab);

Future<int?> readSessionContext(PhoneRpc rpc, SessionTab tab) async {
  final res = await rpc.call('session.context', {
    'agent': tab.agent,
    'sessionId': tab.sessionId,
    if (tab.transcriptPath != null) 'transcriptPath': tab.transcriptPath,
  });
  if (res['known'] != true) return null;
  return (res['percent'] as num?)?.toInt();
}

/// 优先经 `session.chat.context` 读取真实上下文构成明细；遇老常驻进程 `method_not_found` 自动降级到 `session.context`。
Future<ChatContextBreakdown?> readChatContextWithFallback(
  PhoneRpc rpc, {
  required bool allowExtras,
  String? terminalId,
  String? agent,
  String? sessionId,
  String? transcriptPath,
  String? discussion,
  String? member,
  bool refresh = false,
}) async {
  if (allowExtras) {
    try {
      final params = <String, Object?>{
        if (terminalId != null && terminalId.isNotEmpty) 'terminal': terminalId,
        if (discussion != null && discussion.isNotEmpty)
          'discussion': discussion,
        if (member != null && member.isNotEmpty) 'member': member,
        if ((terminalId == null || terminalId.isEmpty) &&
            (discussion == null || discussion.isEmpty) &&
            agent != null &&
            agent.isNotEmpty &&
            sessionId != null &&
            sessionId.isNotEmpty) ...{
          'agent': agent,
          'sessionId': sessionId,
        },
        if (refresh) 'refresh': true,
      };
      final res = await rpc.call('session.chat.context', params);
      if (res.containsKey('known')) {
        return ChatContextBreakdown.fromJson(res);
      }
    } on RpcException catch (e) {
      if (!e.missingMethod) rethrow;
    }
  }
  if (agent != null &&
      agent.isNotEmpty &&
      sessionId != null &&
      sessionId.isNotEmpty) {
    final res = await rpc.call('session.context', {
      'agent': agent,
      'sessionId': sessionId,
      if (transcriptPath != null && transcriptPath.isNotEmpty)
        'transcriptPath': transcriptPath,
    });
    return ChatContextBreakdown.fromJson(res);
  }
  return null;
}

/// 往终端里写一串按键。测试里替换成记下来。
typedef ContextSender = Future<SendOutcome> Function(
  SessionTab tab,
  List<int> raw,
);

/// 标题下面状态行末尾的上下文用量：小圆环加「42%」，圆环已经说明是用量，不再写字。手机终端太窄，Claude 自己状态栏里的百分比常被截掉。
/// 读到百分比就画圆环，只有 token 数时显示读数；点它可以压缩会话。
class ContextMeter extends StatefulWidget {
  const ContextMeter({
    super.key,
    required this.tab,
    required this.model,
    this.read,
    this.send,
    this.gap = statusLineGap,
  });

  final SessionTab tab;
  final PosseAppModel model;

  /// 测试里替换读数的来源。
  final ContextReader? read;

  /// 测试里替换写终端。
  final ContextSender? send;

  /// 前面空出的宽度；由外层自适应行统一排间距时传 0。
  final double gap;

  @override
  State<ContextMeter> createState() => _ContextMeterState();
}

class _ContextMeterState extends State<ContextMeter> {
  int? _percent;
  int? _tokens;
  ChatContextBreakdown? _breakdown;
  Timer? _timer;
  var _unsupported = false;
  var _extrasUnsupported = false;

  bool get _applies =>
      const {
        'claude',
        'codex',
        'antigravity',
        'opencode',
        'grok',
      }.contains(widget.tab.agent) &&
      (widget.tab.sessionId?.isNotEmpty ?? false);

  @override
  void initState() {
    super.initState();
    _refresh();
    _timer = Timer.periodic(const Duration(seconds: 15), (_) {
      if (!appAway) _refresh();
    });
  }

  @override
  void didUpdateWidget(ContextMeter old) {
    super.didUpdateWidget(old);
    // 一轮做完、换了会话时用量才会变
    if (old.tab.state != widget.tab.state ||
        old.tab.sessionId != widget.tab.sessionId ||
        old.tab.agent != widget.tab.agent) {
      if (old.tab.sessionId != widget.tab.sessionId ||
          old.tab.agent != widget.tab.agent) {
        _percent = null;
        _tokens = null;
        _breakdown = null;
      }
      _refresh();
    }
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  Future<void> _refresh() async {
    if (_unsupported || !_applies) return;
    final read = widget.read;
    final rpc = widget.model.rpc;
    if (read == null && rpc == null) return;
    final tab = widget.tab;
    try {
      if (read != null) {
        if (tab.agent == 'grok') return;
        final val = await read(tab);
        if (mounted &&
            tab.sessionId == widget.tab.sessionId &&
            tab.agent == widget.tab.agent) {
          setState(() {
            if (tab.agent == 'antigravity') {
              _tokens = val;
              _percent = null;
            } else {
              _percent = val;
            }
          });
        }
        return;
      }
      final allowExtras =
          !_extrasUnsupported &&
          (widget.model.hostStatus == null || widget.model.supportsChatExtras);
      ChatContextBreakdown? bd;
      if (allowExtras) {
        try {
          final res = await rpc!.call('session.chat.context', {
            if (tab.terminalId.isNotEmpty) 'terminal': tab.terminalId,
            if (tab.terminalId.isEmpty) ...{
              'agent': tab.agent,
              'sessionId': tab.sessionId,
            },
          });
          if (res.containsKey('known')) {
            bd = ChatContextBreakdown.fromJson(res);
          }
        } on RpcException catch (e) {
          if (e.missingMethod) {
            _extrasUnsupported = true;
          } else {
            rethrow;
          }
        }
      }
      if (bd == null) {
        if (tab.agent == 'grok') return;
        final res = await rpc!.call('session.context', {
          'agent': tab.agent,
          'sessionId': tab.sessionId,
          if (tab.transcriptPath != null) 'transcriptPath': tab.transcriptPath,
        });
        bd = ChatContextBreakdown.fromJson(res);
      }
      if (mounted &&
          tab.sessionId == widget.tab.sessionId &&
          tab.agent == widget.tab.agent) {
        setState(() {
          _breakdown = bd!.known ? bd : null;
          _percent = bd.known ? bd.percent : null;
          _tokens = bd.known && bd.totalTokens > 0 ? bd.totalTokens : null;
        });
      }
    } on RpcException catch (e) {
      if (e.missingMethod) _unsupported = true;
    } catch (_) {
      // 断线之类，下一轮再读
    }
  }

  Future<void> _compact() async {
    final percent = _percent;
    if (percent == null && _tokens == null) return;
    final tab = widget.tab;
    final l = context.l10n;
    final who = chatWho(l, 'assistant', tab.agent);
    final ok = await showModalBottomSheet<bool>(
      context: context,
      showDragHandle: true,
      isScrollControlled: true,
      useSafeArea: true,
      builder: (_) => _ContextMeterSheet(
        model: widget.model,
        agent: tab.agent ?? '',
        who: who,
        percent: percent,
        tokens: _tokens,
        breakdown: _breakdown,
      ),
    );
    if (ok != true || !mounted) return;
    final rpc = widget.model.rpc;
    final send =
        widget.send ??
        (rpc == null
            ? null
            : (SessionTab tab, List<int> raw) => sendTerminal(
                rpc,
                terminal: tab.terminalId,
                expectedSessionId: tab.sessionId,
                requireSessionGuard: tab.agent == 'antigravity',
                raw: raw,
                enter: false,
              ));
    if (send == null) return;
    final outcome = await sendAgentCommand((raw) async {
      if (!mounted ||
          widget.tab.sessionId != tab.sessionId ||
          widget.tab.terminalId != tab.terminalId ||
          widget.tab.agent != tab.agent ||
          !identical(rpc, widget.model.rpc)) {
        return SendOutcome.refused;
      }
      return send(tab, raw);
    }, '/compact');
    final note = sendOutcomeText(l, outcome);
    if (!mounted || note.isEmpty) return;
    ScaffoldMessenger.maybeOf(context)
        ?.showSnackBar(SnackBar(content: Text(note)));
  }

  @override
  Widget build(BuildContext context) {
    final percent = _percent;
    if (!_applies) return const SizedBox.shrink();
    final tokens = _tokens;
    if (percent == null) {
      if (tokens == null) return const SizedBox.shrink();
      return Padding(
        padding: EdgeInsets.only(left: widget.gap),
        child: GestureDetector(
          key: const Key('context-meter'),
          behavior: HitTestBehavior.opaque,
          onTap: () => unawaited(_compact()),
          child: Text(
            context.l10n.chatContextTokens(tokens),
            style: statusLineStyle(PosseColors.of(context).muted),
          ),
        ),
      );
    }
    final c = PosseColors.of(context);
    // 快满时提醒：Claude 到 80% 左右会自动压缩
    final color = percent >= 90
        ? c.danger
        : percent >= 75
        ? c.honey
        : c.muted;
    // 前面的间距放在这里：没有读数时整个不占位置，后面的延迟不会多空一截
    return Semantics(
      label: context.l10n.chatContextUsed(percent),
      button: true,
      excludeSemantics: true,
      child: GestureDetector(
        key: const Key('context-meter'),
        behavior: HitTestBehavior.opaque,
        onTap: () => unawaited(_compact()),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            if (widget.gap > 0) SizedBox(width: widget.gap),
            SizedBox.square(
              dimension: Ic.glyph,
              child: Center(
                child: _ContextGaugePulse(
                  percent: percent,
                  child: ChatContextGaugeIcon(
                    dimension: Ic.glyph,
                    percent: percent,
                  ),
                ),
              ),
            ),
            const SizedBox(width: 2),
            Text('$percent%', style: statusLineStyle(color)),
          ],
        ),
      ),
    );
  }
}

/// 上下文达到 90% 及以上时轻柔呼吸 3 个周期后自动停表，避免常驻满帧空转耗电发热。
class _ContextGaugePulse extends StatefulWidget {
  const _ContextGaugePulse({required this.percent, required this.child});

  final int percent;
  final Widget child;

  @override
  State<_ContextGaugePulse> createState() => _ContextGaugePulseState();
}

class _ContextGaugePulseState extends State<_ContextGaugePulse>
    with TickerProviderStateMixin {
  static const _maxPulseCycles = 3;

  AnimationController? _pulse;
  int _completedCycles = 0;

  bool get _shouldPulse => widget.percent >= 90;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _syncPulse();
  }

  @override
  void didUpdateWidget(_ContextGaugePulse old) {
    super.didUpdateWidget(old);
    if ((old.percent >= 90) != _shouldPulse) {
      if (_shouldPulse) _completedCycles = 0;
      _syncPulse();
    }
  }

  void _onPulseStatus(AnimationStatus status) {
    final pulse = _pulse;
    if (pulse == null || !_shouldPulse) return;
    if (status == AnimationStatus.dismissed) {
      pulse.forward();
    } else if (status == AnimationStatus.completed) {
      _completedCycles++;
      if (_completedCycles < _maxPulseCycles) {
        pulse.reverse();
      } else {
        _syncPulse();
        if (mounted) setState(() {});
      }
    }
  }

  void _syncPulse() {
    final active =
        _shouldPulse &&
        !reduceMotionOf(context) &&
        _completedCycles < _maxPulseCycles;
    if (active && _pulse == null) {
      final ctrl = AnimationController(
        vsync: this,
        duration: const Duration(milliseconds: 1600),
        value: 1.0,
      );
      ctrl.addStatusListener(_onPulseStatus);
      ctrl.reverse();
      _pulse = ctrl;
    } else if (!active && _pulse != null) {
      _pulse!
        ..removeStatusListener(_onPulseStatus)
        ..dispose();
      _pulse = null;
    }
  }

  @override
  void dispose() {
    _pulse?.removeStatusListener(_onPulseStatus);
    _pulse?.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final pulse = _pulse;
    if (pulse == null) return widget.child;
    return RepaintBoundary(
      child: AnimatedBuilder(
        animation: pulse,
        builder: (_, child) =>
            Opacity(opacity: 0.55 + 0.45 * pulse.value, child: child),
        child: widget.child,
      ),
    );
  }
}

/// 上下文用量与套餐额度汇总面板：展示当前会话上下文进度条、同 agent 的 5h/7d 套餐额度以及一键压缩按钮。
class _ContextMeterSheet extends StatefulWidget {
  const _ContextMeterSheet({
    required this.model,
    required this.agent,
    required this.who,
    required this.percent,
    required this.tokens,
    this.breakdown,
  });

  final PosseAppModel model;
  final String agent;
  final String who;
  final int? percent;
  final int? tokens;
  final ChatContextBreakdown? breakdown;

  @override
  State<_ContextMeterSheet> createState() => _ContextMeterSheetState();
}

class _ContextMeterSheetState extends State<_ContextMeterSheet> {
  AgentUsage? _usage;

  @override
  void initState() {
    super.initState();
    unawaited(loadUsageMode());
    unawaited(_loadUsage());
  }

  Future<void> _loadUsage() async {
    final rpc = widget.model.rpc;
    if (rpc == null || widget.agent.isEmpty) return;
    try {
      final res = await rpc.call('usage.get', {});
      if (!mounted) return;
      final status = UsageStatus.fromJson(res);
      for (final u in status.usages) {
        if (u.agent == widget.agent) {
          setState(() => _usage = u);
          break;
        }
      }
    } catch (_) {
      // 旧版电脑端不支持或断线时静默省略套餐额度块，不影响压缩操作
    }
  }

  Color _levelColor(PosseColors c, double percent, {required Color normal}) {
    if (percent >= 90) return c.danger;
    if (percent >= 75) return c.honey;
    return normal;
  }

  @override
  Widget build(BuildContext context) {
    return ValueListenableBuilder<bool>(
      valueListenable: usageRemaining,
      builder: (context, remaining, _) => _buildSheet(context, remaining),
    );
  }

  Widget _buildSheet(BuildContext context, bool remaining) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final percent = widget.percent;
    final tokens = widget.tokens;
    final now = DateTime.now();
    final h24 = use24Hour(context);
    final windows = <UsageWindow>[
      if (_usage case final u? when !u.stale(now))
        for (final w in u.headWindows)
          if (!u.windowUnknown(w, now)) w,
    ];
    final quotaDisplay = resolveContextQuotaDisplay(l, windows);

    return SafeArea(
      top: false,
      child: SingleChildScrollView(
        padding: const EdgeInsets.fromLTRB(16, 0, 16, 16),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Text(
              l.chatCompactConfirm,
              style: TextStyle(
                fontSize: Fs.title,
                fontWeight: Fw.bold,
                color: c.text,
              ),
            ),
            const SizedBox(height: 12),
            if (percent != null || tokens != null) ...[
              Container(
                key: const Key('context-meter-sheet-progress'),
                padding: const EdgeInsets.all(12),
                decoration: BoxDecoration(
                  color: c.fill,
                  borderRadius: BorderRadius.circular(Rd.card),
                ),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Expanded(
                          child: Text(
                            l.chatContextSheetCurrent,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              fontSize: Fs.small,
                              fontWeight: Fw.medium,
                              color: c.muted,
                            ),
                          ),
                        ),
                        const SizedBox(width: 8),
                        Text(
                          percent != null
                              ? '$percent%'
                              : l.chatContextTokens(tokens!),
                          style: mono(
                            Fs.body,
                            color: percent != null
                                ? _levelColor(
                                    c,
                                    percent.toDouble(),
                                    normal: c.text,
                                  )
                                : c.text,
                          ).copyWith(fontWeight: Fw.bold),
                        ),
                      ],
                    ),
                    if (percent != null) ...[
                      const SizedBox(height: 8),
                      ClipRRect(
                        borderRadius: BorderRadius.circular(Rd.pill),
                        child: LinearProgressIndicator(
                          value: (percent / 100).clamp(0.0, 1.0),
                          minHeight: 6,
                          color: _levelColor(
                            c,
                            percent.toDouble(),
                            normal: c.accent,
                          ),
                          backgroundColor: c.fill,
                        ),
                      ),
                      if (percent >= 90) ...[
                        const SizedBox(height: 8),
                        Text(
                          l.chatContextSheetHighWarn,
                          style: TextStyle(
                            fontSize: Fs.small,
                            color: c.danger,
                            height: Lh.body,
                          ),
                        ),
                      ],
                    ],
                    if (widget.breakdown case final bd?
                        when bd.categories.isNotEmpty) ...[
                      const SizedBox(height: 8),
                      for (final cat in bd.categories)
                        if (cat.kind == 'used' || cat.kind == 'buffer')
                          Padding(
                            padding: const EdgeInsets.symmetric(vertical: 2),
                            child: Row(
                              children: [
                                Expanded(
                                  child: Text(
                                    cat.name.isNotEmpty ? cat.name : cat.id,
                                    maxLines: 1,
                                    overflow: TextOverflow.ellipsis,
                                    style: TextStyle(
                                      fontSize: Fs.tiny,
                                      color: c.muted,
                                    ),
                                  ),
                                ),
                                const SizedBox(width: 8),
                                Text(
                                  formatCompactTokens(cat.tokens),
                                  style: mono(Fs.tiny, color: c.text),
                                ),
                              ],
                            ),
                          ),
                    ],
                  ],
                ),
              ),
              const SizedBox(height: 12),
            ],
            if (quotaDisplay.rows.isNotEmpty) ...[
              Container(
                key: const Key('context-meter-sheet-quota'),
                padding: const EdgeInsets.all(12),
                decoration: BoxDecoration(
                  color: c.fill,
                  borderRadius: BorderRadius.circular(Rd.card),
                ),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Expanded(
                          child: Text(
                            l.chatContextSheetQuota,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              fontSize: Fs.small,
                              fontWeight: Fw.medium,
                              color: c.muted,
                            ),
                          ),
                        ),
                        if (quotaDisplay.poolTitle.isNotEmpty) ...[
                          const SizedBox(width: 8),
                          Flexible(
                            child: Text(
                              quotaDisplay.poolTitle,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: Fs.small,
                                fontWeight: Fw.medium,
                                color: c.muted,
                              ),
                            ),
                          ),
                        ],
                      ],
                    ),
                    for (final row in quotaDisplay.rows) ...[
                      const SizedBox(height: 8),
                      Row(
                        children: [
                          Expanded(
                            child: Text(
                              row.label,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: Fs.small,
                                color: c.text,
                              ),
                            ),
                          ),
                          if (resetText(l, row.window.resetsAt, now, h24: h24)
                              case final reset when reset.isNotEmpty) ...[
                            const SizedBox(width: 8),
                            Flexible(
                              child: Text(
                                reset,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                textAlign: TextAlign.end,
                                style: TextStyle(
                                  fontSize: Fs.small,
                                  color: c.muted,
                                ),
                              ),
                            ),
                          ],
                        ],
                      ),
                      const SizedBox(height: 4),
                      Row(
                        children: [
                          Expanded(
                            child: ClipRRect(
                              borderRadius: BorderRadius.circular(Rd.pill),
                              child: LinearProgressIndicator(
                                value:
                                    (shownPercent(row.window, remaining) / 100)
                                        .clamp(0.0, 1.0),
                                minHeight: 4,
                                color: _levelColor(
                                  c,
                                  row.window.percent,
                                  normal: c.accent,
                                ),
                                backgroundColor: c.fill,
                              ),
                            ),
                          ),
                          const SizedBox(width: 8),
                          Text(
                            l.usageShownPercent(
                              remaining ? l.usageRemaining : l.usageUsed,
                              '${shownPercent(row.window, remaining).round()}%',
                            ),
                            style: mono(
                              Fs.small,
                              color: _levelColor(
                                c,
                                row.window.percent,
                                normal: c.text,
                              ),
                            ).copyWith(fontWeight: Fw.medium),
                          ),
                        ],
                      ),
                    ],
                  ],
                ),
              ),
              const SizedBox(height: 12),
            ],
            Text(
              percent == null
                  ? l.chatCompactBodyGeneral(widget.who)
                  : l.chatCompactBody(percent, widget.who),
              style: TextStyle(
                fontSize: Fs.body,
                color: c.muted,
                height: Lh.body,
              ),
            ),
            const SizedBox(height: 16),
            Row(
              children: [
                Expanded(
                  child: FilledButton(
                    style: FilledButton.styleFrom(
                      backgroundColor: c.fill,
                      foregroundColor: c.text,
                    ),
                    onPressed: () => Navigator.of(context).pop(false),
                    child: Text(l.commonCancel),
                  ),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: FilledButton(
                    onPressed: () => Navigator.of(context).pop(true),
                    child: Text(l.chatCompactButton),
                  ),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}

class ContextQuotaRow {
  const ContextQuotaRow({required this.label, required this.window});

  final String label;
  final UsageWindow window;
}

class ContextQuotaDisplay {
  const ContextQuotaDisplay({required this.poolTitle, required this.rows});

  final String poolTitle;
  final List<ContextQuotaRow> rows;
}

/// 将同 agent 的套餐额度窗口整理为紧凑展示模型：
/// - 多个窗口共享同一命名模型池（如 Antigravity 的 `Gemini Models` 5 小时 + 每周）时，
///   将池名提升至区块标题行右侧，各行直接显示时间窗口，避免两条重复显示相同池名；
/// - 其余情况统一委托 [windowName] 生成本地化标签（含 Grok 分池与 Claude/Codex 周期）。
ContextQuotaDisplay resolveContextQuotaDisplay(
  AppLocalizations l,
  List<UsageWindow> windows,
) {
  if (windows.isEmpty) {
    return const ContextQuotaDisplay(poolTitle: '', rows: []);
  }
  final firstName = windows.first.name;
  final sharedPool =
      windows.length > 1 &&
      firstName.isNotEmpty &&
      windows.every((w) => w.name == firstName && w.minutes > 0);
  if (sharedPool) {
    return ContextQuotaDisplay(
      poolTitle: firstName,
      rows: [
        for (final w in windows)
          ContextQuotaRow(label: windowLabel(l, w.minutes), window: w),
      ],
    );
  }
  return ContextQuotaDisplay(
    poolTitle: '',
    rows: [
      for (final w in windows)
        ContextQuotaRow(label: windowName(l, w), window: w),
    ],
  );
}
