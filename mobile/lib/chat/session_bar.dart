import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../ui/loading.dart';
import '../workspace/models.dart';
import 'battery_label.dart';
import 'context_meter.dart';
import 'latency_label.dart';
import 'transcript.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';

/// 会话页和终端页共用的顶栏标题：agent 图标、标题，下面一行是状态；和电脑断开时这一行临时换成重连进度。
class SessionTitle extends StatelessWidget {
  const SessionTitle({
    super.key,
    required this.tab,
    this.model,
    this.ended = false,
    this.showContext = true,
  });

  final SessionTab tab;

  /// 给了就在和电脑断开时把下方状态行临时换成重连进度。
  final PosseAppModel? model;

  /// 是否在顶栏状态行内显示紧凑 ContextMeter（终端页开启，对话页统一收口到底栏上下文表盘）。
  final bool showContext;

  @override
  Widget build(BuildContext context) {
    final model = this.model;
    if (model == null) {
      return _content(context, offline: false, connecting: false, ended: false);
    }
    return ListenableBuilder(
      listenable: model,
      builder: (context, _) => _content(
        context,
        offline: model.rpc == null || model.connecting,
        connecting: model.connecting,
        ended: ended,
      ),
    );
  }

  /// 会话的终端已经不在了（关掉了，或者常驻进程重启过）。
  final bool ended;

  Widget _content(
    BuildContext context, {
    required bool offline,
    required bool connecting,
    required bool ended,
  }) {
    final c = PosseColors.of(context);
    // 断线时手上的状态已经过时，不显示；会话结束了也没有状态可言
    final state = offline || ended ? AgentState.none : tab.shown;
    final l = context.l10n;
    final stateText = ended
        ? l.chatStateEnded
        : switch (state) {
            AgentState.working =>
              tab.toolName == null
                  ? l.chatStateWorking
                  : l.chatStateUsingTool(tab.toolName!),
            AgentState.waiting => l.chatStateWaiting,
            AgentState.done || AgentState.unread => l.chatStateDone,
            AgentState.tasks => l.chatStateTasks,
            AgentState.background => l.chatStateBackground,
            AgentState.starting => l.chatStateStarting,
            _ =>
              tab.agent == null
                  ? l.chatTerminal
                  : chatWho(l, 'assistant', tab.agent),
          };
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      mainAxisSize: MainAxisSize.min,
      children: [
        Row(
          children: [
            AgentTile(
              agent: tab.agent,
              size: Ic.medium,
              pinned: tab.pinned,
              parked: tab.parked,
              lark: tab.lark,
            ),
            const SizedBox(width: 6),
            Expanded(
              child: Text(
                cleanTitle(tab.title),
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: Fs.title,
                  fontWeight: Fw.bold,
                  color: c.text,
                ),
              ),
            ),
          ],
        ),
        const SizedBox(height: 2),
        AnimatedSwitcher(
          duration: const Duration(milliseconds: 200),
          layoutBuilder: (current, previous) => Stack(
            alignment: Alignment.centerLeft,
            children: [...previous, ?current],
          ),
          child: offline && !ended
              ? _reconnecting(l, c, connecting)
              : _stateRow(context, c, l, state, stateText, ended),
        ),
      ],
    );
  }
}

extension on SessionTitle {
  /// 状态文字优先放全；后面的上下文、延迟、线路按顺序跟上，放不下的整项不显示，不把状态挤成省略号。
  Widget _stateRow(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
    AgentState state,
    String stateText,
    bool ended,
  ) {
    final model = this.model;
    final glyph = hasGlyph(state);
    final style = statusLineStyle(
      state == AgentState.waiting ? c.honey : c.muted,
    );
    // 单行高度：状态文字优先放全，尾部各指标按顺序排入，放不下的整项隐藏（不触发 RenderFlex 溢出，也不裁半截图标）。
    final painter = TextPainter(
      text: TextSpan(text: stateText, style: style),
      textDirection: Directionality.of(context),
      textScaler: MediaQuery.textScalerOf(context),
      maxLines: 1,
    )..layout();
    final line = painter.height;
    painter.dispose();
    return LayoutBuilder(
      key: const ValueKey('state'),
      builder: (context, constraints) => Row(
        children: [
          // 没有图标（普通终端、看过的完成）时不留空位，文字和标题左边对齐
          if (glyph) ...[
            StatusHex(state: state, size: Ic.glyph),
            const SizedBox(width: 4),
          ],
          ConstrainedBox(
            constraints: BoxConstraints(
              maxWidth: (constraints.maxWidth - (glyph ? Ic.glyph + 4 : 0))
                  .clamp(0.0, double.infinity),
            ),
            child: Text(
              stateText,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: style,
            ),
          ),
          if (model != null && !ended)
            Expanded(
              child: SizedBox(
                height: line < Ic.small ? Ic.small : line,
                child: _SingleLineFitRow(
                  preferredGap: 8,
                  minGap: 4,
                  children: [
                    if (showContext) ContextMeter(tab: tab, model: model, gap: 0),
                    ValueListenableBuilder<int>(
                      valueListenable: model.latencyNotifier,
                      builder: (context, _, _) => LatencyLabel(
                        latency: model.latency,
                        unresponsive: model.unresponsive,
                        route: shortRouteLabel(
                          l,
                          model.connectedUrl,
                          peerRoute: model.tailscalePeerRoute,
                        ),
                        alignment: AlignmentDirectional.centerStart,
                        gap: 0,
                        size: Ic.inline,
                      ),
                    ),
                    HostBatteryLabel(
                      battery: model.hostBattery,
                      gap: 0,
                      size: Ic.inline,
                    ),
                  ],
                ),
              ),
            ),
        ],
      ),
    );
  }

  Widget _reconnecting(AppLocalizations l, PosseColors c, bool connecting) {
    return Row(
      key: const ValueKey('reconnecting'),
      children: [
        HexSpinner(size: Ic.glyph, color: c.honey),
        const SizedBox(width: 4),
        Flexible(
          child: Text(
            connecting ? l.chatConnecting : l.chatReconnecting,
            overflow: TextOverflow.ellipsis,
            style: statusLineStyle(c.honey),
          ),
        ),
      ],
    );
  }
}

/// 单行整项裁剪行：按子项固有宽度从左到右排布并统一分配项前间距；
/// 窄屏下当收敛间距至 [minGap] 能多放下整项指标（如 360dp 屏幕上的电脑电量）时自动平滑收紧，
/// 仍放不下的项整项隐藏，避免紧约束下触发 RenderFlex 溢出或露出半截图标。
class _SingleLineFitRow extends MultiChildRenderObjectWidget {
  const _SingleLineFitRow({
    required super.children,
    this.preferredGap = 8,
    this.minGap = 4,
  }) : assert(preferredGap >= minGap && minGap >= 0);

  final double preferredGap;
  final double minGap;

  @override
  RenderObject createRenderObject(BuildContext context) =>
      _RenderSingleLineFitRow(preferredGap, minGap);

  @override
  void updateRenderObject(
    BuildContext context,
    _RenderSingleLineFitRow renderObject,
  ) {
    renderObject
      ..preferredGap = preferredGap
      ..minGap = minGap;
  }
}

class _FitRowParentData extends ContainerBoxParentData<RenderBox> {
  var visible = false;
}

class _RenderSingleLineFitRow extends RenderBox
    with
        ContainerRenderObjectMixin<RenderBox, _FitRowParentData>,
        RenderBoxContainerDefaultsMixin<RenderBox, _FitRowParentData> {
  _RenderSingleLineFitRow(this._preferredGap, this._minGap);

  double _preferredGap;
  double _minGap;

  set preferredGap(double value) {
    if (_preferredGap == value) return;
    _preferredGap = value;
    markNeedsLayout();
  }

  set minGap(double value) {
    if (_minGap == value) return;
    _minGap = value;
    markNeedsLayout();
  }

  @override
  void setupParentData(RenderBox child) {
    if (child.parentData is! _FitRowParentData) {
      child.parentData = _FitRowParentData();
    }
  }

  int _fitCount(List<RenderBox> items, double maxW, double gap) {
    var x = 0.0;
    var count = 0;
    for (final item in items) {
      final next = x + gap + item.size.width;
      if (next <= maxW + 0.01) {
        x = next;
        count++;
      } else {
        break;
      }
    }
    return count;
  }

  @override
  void performLayout() {
    final maxW = constraints.maxWidth;
    final maxH = constraints.maxHeight;
    final childConstraints = BoxConstraints(
      minWidth: 0,
      maxWidth: double.infinity,
      minHeight: 0,
      maxHeight: maxH,
    );
    final items = <RenderBox>[];
    var child = firstChild;
    while (child != null) {
      final pd = child.parentData! as _FitRowParentData;
      child.layout(childConstraints, parentUsesSize: true);
      pd.visible = false;
      pd.offset = Offset.zero;
      if (child.size.width > 0) {
        items.add(child);
      }
      child = pd.nextSibling;
    }

    final nPref = _fitCount(items, maxW, _preferredGap);
    final nMin = _fitCount(items, maxW, _minGap);
    final count = nMin > nPref ? nMin : nPref;

    var gap = _preferredGap;
    if (count > 0 && nMin > nPref) {
      var sumW = 0.0;
      for (var i = 0; i < count; i++) {
        sumW += items[i].size.width;
      }
      gap = ((maxW - sumW) / count).clamp(_minGap, _preferredGap);
    }

    var x = 0.0;
    var usedH = 0.0;
    for (var i = 0; i < count; i++) {
      final item = items[i];
      final pd = item.parentData! as _FitRowParentData;
      pd.visible = true;
      x += gap;
      pd.offset = Offset(x, 0);
      x += item.size.width;
      if (item.size.height > usedH) usedH = item.size.height;
    }

    final height = constraints.hasBoundedHeight ? maxH : usedH;
    for (var i = 0; i < count; i++) {
      final item = items[i];
      final pd = item.parentData! as _FitRowParentData;
      pd.offset = Offset(pd.offset.dx, (height - item.size.height) / 2);
    }
    size = constraints.constrain(Size(x, height));
  }

  @override
  void paint(PaintingContext context, Offset offset) {
    var child = firstChild;
    while (child != null) {
      final pd = child.parentData! as _FitRowParentData;
      if (pd.visible) {
        context.paintChild(child, pd.offset + offset);
      }
      child = pd.nextSibling;
    }
  }

  @override
  bool hitTestChildren(BoxHitTestResult result, {required Offset position}) {
    var child = lastChild;
    while (child != null) {
      final pd = child.parentData! as _FitRowParentData;
      if (pd.visible) {
        final hit = result.addWithPaintOffset(
          offset: pd.offset,
          position: position,
          hitTest: (res, transformed) =>
              child!.hitTest(res, position: transformed),
        );
        if (hit) return true;
      }
      child = pd.previousSibling;
    }
    return false;
  }

  @override
  void visitChildrenForSemantics(RenderObjectVisitor visitor) {
    var child = firstChild;
    while (child != null) {
      final pd = child.parentData! as _FitRowParentData;
      if (pd.visible) visitor(child);
      child = pd.nextSibling;
    }
  }
}
