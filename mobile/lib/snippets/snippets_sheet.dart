import 'dart:async';

import 'package:flutter/material.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'snippets_model.dart';

/// 手机端常用提示词片段底部抽屉（终端、对话页、机器人对话页共用）。
/// 常态仅展示「填入输入框」与「直接发送」；开启右上角管理开关后展示置顶、排序、编辑与删除。
Future<SnippetPickResult?> showSnippetsSheet(
  BuildContext context, {
  required PosseAppModel model,
  bool allowSend = true,
}) {
  final c = PosseColors.of(context);
  return showModalBottomSheet<SnippetPickResult>(
    context: context,
    backgroundColor: c.canvas,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    builder: (sheet) => SizedBox(
      height: MediaQuery.sizeOf(sheet).height * 0.72,
      child: SnippetsPanelBody(
        model: model,
        allowSend: allowSend,
        onPick: (res) => Navigator.of(sheet).pop(res),
      ),
    ),
  );
}

/// 可复用的常用片段列表主体：同时用于独立抽屉（对话页/机器人页）与终端 `/` 快捷面板的「片段」页签。
class SnippetsPanelBody extends StatefulWidget {
  const SnippetsPanelBody({
    super.key,
    required this.model,
    this.allowSend = true,
    required this.onPick,
    this.headerPadding,
    this.listPadding,
  });

  final PosseAppModel model;
  final bool allowSend;
  final ValueChanged<SnippetPickResult> onPick;
  final EdgeInsetsGeometry? headerPadding;
  final EdgeInsets? listPadding;

  @override
  State<SnippetsPanelBody> createState() => _SnippetsPanelBodyState();
}

class _SnippetsPanelBodyState extends State<SnippetsPanelBody> {
  final _search = TextEditingController();
  var _query = '';
  var _managing = false;
  String? _confirmDeleteId;
  var _dragging = false;
  var _dragToken = 0;
  List<PromptSnippet>? _dragFrozen;
  List<PromptSnippet>? _pendingFresh;
  String? _statusErr;

  @override
  void initState() {
    super.initState();
    if (widget.model.canEditSnippets) {
      unawaited(widget.model.refreshSnippets(force: true));
    }
  }

  @override
  void dispose() {
    _search.dispose();
    super.dispose();
  }

  List<PromptSnippet> _effectiveItems(AppLocalizations l) {
    final model = widget.model;
    if (model.snippetsLoaded || model.snippets.isNotEmpty) {
      return model.snippets;
    }
    return defaultPromptSnippets(l);
  }

  void _releaseDrag(int token) {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || token != _dragToken) return;
      _dragging = false;
      _dragFrozen = null;
      final pending = _pendingFresh;
      _pendingFresh = null;
      if (pending != null) {
        setState(() {});
      }
    });
  }

  Future<void> _openEditor([PromptSnippet? item]) async {
    final c = PosseColors.of(context);
    final saved = await showModalBottomSheet<bool>(
      context: context,
      backgroundColor: c.card,
      showDragHandle: true,
      isScrollControlled: true,
      useSafeArea: true,
      builder: (_) => _SnippetEditorSheet(model: widget.model, item: item),
    );
    if (saved == true && mounted) {
      setState(() {
        _confirmDeleteId = null;
        _statusErr = null;
      });
    }
  }

  Future<void> _togglePin(PromptSnippet item) async {
    try {
      await widget.model.saveSnippet(
        id: item.id,
        title: item.title,
        text: item.text,
        pinned: !item.pinned,
      );
      if (mounted) {
        setState(() {
          _confirmDeleteId = null;
          _statusErr = null;
        });
      }
    } catch (e) {
      if (mounted) setState(() => _statusErr = e.toString());
    }
  }

  Future<void> _deleteConfirmed(PromptSnippet item) async {
    try {
      await widget.model.deleteSnippet(item.id);
      if (mounted) {
        setState(() {
          _confirmDeleteId = null;
          _statusErr = null;
        });
      }
    } catch (e) {
      if (mounted) setState(() => _statusErr = e.toString());
    }
  }

  void _moveItem(List<PromptSnippet> current, int index, int delta) {
    final target = index + delta;
    if (index < 0 ||
        index >= current.length ||
        target < 0 ||
        target >= current.length) {
      return;
    }
    if (current[index].pinned != current[target].pinned) return;
    final next = List<PromptSnippet>.of(current);
    final tmp = next[index];
    next[index] = next[target];
    next[target] = tmp;
    final normalized = normalizeSnippetOrder(next);
    setState(() => _confirmDeleteId = null);
    unawaited(
      widget.model.reorderSnippets(normalized).catchError((Object e) {
        if (mounted) setState(() => _statusErr = e.toString());
      }),
    );
  }

  void _onReorder(List<PromptSnippet> current, int from, int to) {
    if (from == to ||
        from < 0 ||
        from >= current.length ||
        to < 0 ||
        to >= current.length) {
      return;
    }
    final next = List<PromptSnippet>.of(current);
    var moved = next.removeAt(from);
    // 跨过置顶/普通分界线时，按落点自动切换 pinned 状态，避免被 NormalizeOrder 弹回原组
    final pinnedCountBefore = current.where((it) => it.pinned).length;
    if (moved.pinned && to >= pinnedCountBefore) {
      moved = moved.copyWith(pinned: false);
    } else if (!moved.pinned &&
        pinnedCountBefore > 0 &&
        to < pinnedCountBefore) {
      moved = moved.copyWith(pinned: true);
    }
    next.insert(to, moved);
    final normalized = normalizeSnippetOrder(next);
    _dragFrozen = normalized;
    unawaited(
      widget.model.reorderSnippets(normalized).catchError((Object e) {
        if (mounted) setState(() => _statusErr = e.toString());
      }),
    );
  }

  @override
  Widget build(BuildContext context) {
    return ListenableBuilder(
      listenable: widget.model,
      builder: (context, _) {
        final c = PosseColors.of(context);
        final l = context.l10n;
        final canEdit = widget.model.canEditSnippets;
        if (!canEdit && _managing) {
          _managing = false;
          _confirmDeleteId = null;
        }
        final liveItems = _effectiveItems(l);
        if (_dragging) {
          _pendingFresh = liveItems;
        }
        final source = _dragging ? (_dragFrozen ?? liveItems) : liveItems;
        final q = _query.trim().toLowerCase();
        final searching = q.isNotEmpty;
        final shown = !searching
            ? source
            : [
                for (final it in source)
                  if (it.title.toLowerCase().contains(q) ||
                      it.text.toLowerCase().contains(q))
                    it,
              ];
        final bottomInset = MediaQuery.paddingOf(context).bottom;
        final canReorder = _managing && canEdit && !searching && shown.length > 1;
        final offline = widget.model.rpc == null;
        final oldHost =
            !offline &&
            widget.model.hostStatus != null &&
            !widget.model.snippetsSupported;

        Widget buildRow(int i) {
          final item = shown[i];
          final canMoveUp =
              !searching && i > 0 && shown[i - 1].pinned == item.pinned;
          final canMoveDown =
              !searching &&
              i + 1 < shown.length &&
              shown[i + 1].pinned == item.pinned;
          return _SnippetRow(
            item: item,
            first: i == 0,
            last: i == shown.length - 1,
            allowSend: widget.allowSend,
            managing: _managing,
            confirmingDelete: _confirmDeleteId == item.id,
            canMoveUp: canMoveUp,
            canMoveDown: canMoveDown,
            onInsert: () =>
                widget.onPick(SnippetPickResult(text: item.text, send: false)),
            onSend: () =>
                widget.onPick(SnippetPickResult(text: item.text, send: true)),
            onPin: () => unawaited(_togglePin(item)),
            onMoveUp: () => _moveItem(shown, i, -1),
            onMoveDown: () => _moveItem(shown, i, 1),
            onEdit: () => unawaited(_openEditor(item)),
            onRequestDelete: () => setState(() => _confirmDeleteId = item.id),
            onConfirmDelete: () => unawaited(_deleteConfirmed(item)),
            onCancelDelete: () => setState(() => _confirmDeleteId = null),
          );
        }

        final headerPad =
            widget.headerPadding ?? const EdgeInsets.fromLTRB(16, 0, 16, 10);
        final bodyListPad =
            widget.listPadding ??
            EdgeInsets.fromLTRB(16, 2, 16, bottomInset + 16);

        return Column(
          children: [
            // 搜索框置顶并列管理开关与新建按钮
            Padding(
              padding: headerPad,
              child: Row(
                children: [
                  Expanded(
                    child: TextField(
                      key: const Key('snippets-sheet-search'),
                      controller: _search,
                      textAlignVertical: TextAlignVertical.center,
                      onChanged: (v) => setState(() {
                        _query = v;
                        _confirmDeleteId = null;
                      }),
                      style: TextStyle(fontSize: Fs.body, color: c.text),
                      decoration: InputDecoration(
                        isDense: true,
                        filled: true,
                        fillColor: c.card,
                        contentPadding: const EdgeInsets.only(right: 12),
                        hintText: l.snippetsSearchHint,
                        hintStyle: TextStyle(fontSize: Fs.body, color: c.faint),
                        border: OutlineInputBorder(
                          borderRadius: BorderRadius.circular(Rd.input),
                          borderSide: BorderSide(color: c.line),
                        ),
                        enabledBorder: OutlineInputBorder(
                          borderRadius: BorderRadius.circular(Rd.input),
                          borderSide: BorderSide(color: c.line),
                        ),
                        focusedBorder: OutlineInputBorder(
                          borderRadius: BorderRadius.circular(Rd.input),
                          borderSide: BorderSide(color: c.accent),
                        ),
                        prefixIcon: ReiconView(
                          Reicons.search,
                          size: Ic.medium,
                          color: c.faint,
                        ),
                        prefixIconConstraints: const BoxConstraints.tightFor(
                          width: 38,
                          height: 38,
                        ),
                        suffixIcon: _query.isEmpty
                            ? null
                            : GestureDetector(
                                behavior: HitTestBehavior.opaque,
                                onTap: () {
                                  _search.clear();
                                  setState(() {
                                    _query = '';
                                    _confirmDeleteId = null;
                                  });
                                },
                                child: Center(
                                  child: ReiconView(
                                    Reicons.close,
                                    size: Ic.inline,
                                    color: c.muted,
                                  ),
                                ),
                              ),
                        suffixIconConstraints: const BoxConstraints.tightFor(
                          width: 36,
                          height: 36,
                        ),
                      ),
                    ),
                  ),
                  if (canEdit) ...[
                    const SizedBox(width: 6),
                    Semantics(
                      button: true,
                      selected: _managing,
                      label: _managing ? l.snippetsExitManage : l.snippetsManage,
                      child: Material(
                        color: _managing ? c.soft(c.accent) : c.card,
                        shape: RoundedRectangleBorder(
                          borderRadius: BorderRadius.circular(Rd.input),
                          side: BorderSide(
                            color: _managing ? Colors.transparent : c.line,
                          ),
                        ),
                        child: InkWell(
                          key: const Key('snippets-sheet-manage'),
                          borderRadius: BorderRadius.circular(Rd.input),
                          onTap: () => setState(() {
                            _managing = !_managing;
                            _confirmDeleteId = null;
                          }),
                          child: SizedBox(
                            width: 38,
                            height: 38,
                            child: Center(
                              child: ReiconView(
                                Reicons.settings,
                                size: Ic.medium,
                                color: _managing ? c.accent : c.muted,
                              ),
                            ),
                          ),
                        ),
                      ),
                    ),
                    const SizedBox(width: 6),
                    Semantics(
                      button: true,
                      label: l.snippetsNew,
                      child: Material(
                        color: c.card,
                        shape: RoundedRectangleBorder(
                          borderRadius: BorderRadius.circular(Rd.input),
                          side: BorderSide(color: c.line),
                        ),
                        child: InkWell(
                          key: const Key('snippets-sheet-new'),
                          borderRadius: BorderRadius.circular(Rd.input),
                          onTap: () => unawaited(_openEditor()),
                          child: SizedBox(
                            width: 38,
                            height: 38,
                            child: Center(
                              child: ReiconView(
                                Reicons.add,
                                size: Ic.medium,
                                color: c.accent,
                              ),
                            ),
                          ),
                        ),
                      ),
                    ),
                  ],
                ],
              ),
            ),
            if (oldHost || offline || _statusErr != null)
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 0, 16, 10),
                child: Container(
                  width: double.infinity,
                  padding: const EdgeInsets.symmetric(
                    horizontal: 12,
                    vertical: 8,
                  ),
                  decoration: BoxDecoration(
                    color: _statusErr != null ? c.soft(c.danger) : c.card,
                    borderRadius: BorderRadius.circular(Rd.input),
                  ),
                  child: Text(
                    _statusErr ??
                        (oldHost
                            ? l.snippetsUpgradeHint
                            : l.snippetsOfflineHint),
                    style: TextStyle(
                      fontSize: Fs.small,
                      color: _statusErr != null ? c.danger : c.muted,
                    ),
                  ),
                ),
              ),
            Expanded(
              child: shown.isEmpty
                  ? Center(
                      child: Padding(
                        padding: EdgeInsets.fromLTRB(
                          24,
                          24,
                          24,
                          bottomInset + 24,
                        ),
                        child: Text(
                          searching ? l.snippetsNoMatch : l.snippetsEmpty,
                          style: TextStyle(fontSize: Fs.body, color: c.muted),
                          textAlign: TextAlign.center,
                        ),
                      ),
                    )
                  : canReorder
                  ? ReorderableListView.builder(
                      padding: bodyListPad,
                      buildDefaultDragHandles: false,
                      itemCount: shown.length,
                      onReorderStart: (_) {
                        _dragToken++;
                        _dragging = true;
                        _dragFrozen = List<PromptSnippet>.of(shown);
                      },
                      proxyDecorator: (child, _, _) {
                        final token = _dragToken;
                        return _DragProxyLife(
                          onDispose: () => _releaseDrag(token),
                          child: Material(
                            color: c.raised,
                            shadowColor: PosseColors.lift,
                            elevation: 6,
                            borderRadius: BorderRadius.circular(Rd.card),
                            child: child,
                          ),
                        );
                      },
                      onReorderItem: (oldIndex, newIndex) {
                        _onReorder(shown, oldIndex, newIndex);
                      },
                      itemBuilder: (context, i) =>
                          ReorderableDelayedDragStartListener(
                            key: ValueKey(shown[i].id),
                            index: i,
                            child: buildRow(i),
                          ),
                    )
                  : ListView.builder(
                      padding: bodyListPad,
                      itemCount: shown.length,
                      itemBuilder: (context, i) => buildRow(i),
                    ),
            ),
          ],
        );
      },
    );
  }
}

class _DragProxyLife extends StatefulWidget {
  const _DragProxyLife({required this.onDispose, required this.child});

  final VoidCallback onDispose;
  final Widget child;

  @override
  State<_DragProxyLife> createState() => _DragProxyLifeState();
}

class _DragProxyLifeState extends State<_DragProxyLife> {
  @override
  void dispose() {
    widget.onDispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => widget.child;
}

/// 一体式分组列表行：组首/组尾共用 Rd.card 圆角，组内仅以细线分隔。
/// 常态仅展示「填入输入框」与「直接发送」；开启管理态后展开置顶、上下移、编辑与删除。
class _SnippetRow extends StatelessWidget {
  const _SnippetRow({
    required this.item,
    required this.first,
    required this.last,
    required this.allowSend,
    required this.managing,
    required this.confirmingDelete,
    required this.canMoveUp,
    required this.canMoveDown,
    required this.onInsert,
    required this.onSend,
    required this.onPin,
    required this.onMoveUp,
    required this.onMoveDown,
    required this.onEdit,
    required this.onRequestDelete,
    required this.onConfirmDelete,
    required this.onCancelDelete,
  });

  final PromptSnippet item;
  final bool first;
  final bool last;
  final bool allowSend;
  final bool managing;
  final bool confirmingDelete;
  final bool canMoveUp;
  final bool canMoveDown;
  final VoidCallback onInsert;
  final VoidCallback onSend;
  final VoidCallback onPin;
  final VoidCallback onMoveUp;
  final VoidCallback onMoveDown;
  final VoidCallback onEdit;
  final VoidCallback onRequestDelete;
  final VoidCallback onConfirmDelete;
  final VoidCallback onCancelDelete;

  Widget _iconAction({
    required Key key,
    required ReiconData icon,
    required String label,
    required Color color,
    required VoidCallback onTap,
  }) {
    return Semantics(
      button: true,
      label: label,
      child: InkWell(
        key: key,
        borderRadius: BorderRadius.circular(Rd.pill),
        onTap: onTap,
        child: SizedBox(
          width: 30,
          height: 30,
          child: Center(
            child: ReiconView(icon, size: Ic.small, color: color),
          ),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final preview = item.displayPreview;
    final radius = BorderRadius.vertical(
      top: first ? const Radius.circular(Rd.card) : Radius.zero,
      bottom: last ? const Radius.circular(Rd.card) : Radius.zero,
    );
    return DecoratedBox(
      decoration: BoxDecoration(
        color: c.card,
        borderRadius: radius,
        border: Border(
          top: first ? BorderSide(color: c.line) : BorderSide.none,
          left: BorderSide(color: c.line),
          right: BorderSide(color: c.line),
          bottom: last ? BorderSide(color: c.line) : BorderSide.none,
        ),
      ),
      child: Material(
        color: Colors.transparent,
        borderRadius: radius,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            InkWell(
              key: Key('snippet-card-${item.id}'),
              borderRadius: radius,
              onTap: managing ? null : onInsert,
              child: Padding(
                padding: const EdgeInsets.fromLTRB(14, 10, 8, 10),
                child: Row(
                  children: [
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Row(
                            children: [
                              if (item.pinned) ...[
                                ReiconView(
                                  Reicons.pin,
                                  size: Ic.glyph,
                                  color: c.accent,
                                ),
                                const SizedBox(width: 4),
                              ],
                              Expanded(
                                child: Text(
                                  item.displayTitle,
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                  style: TextStyle(
                                    fontSize: Fs.body,
                                    fontWeight: Fw.medium,
                                    color: c.text,
                                  ),
                                ),
                              ),
                            ],
                          ),
                          if (preview.isNotEmpty) ...[
                            const SizedBox(height: 2),
                            Text(
                              preview,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: Fs.small,
                                height: Lh.body,
                                color: c.muted,
                              ),
                            ),
                          ],
                        ],
                      ),
                    ),
                    const SizedBox(width: 6),
                    if (managing && confirmingDelete) ...[
                      GestureDetector(
                        key: Key('snippet-delete-confirm-${item.id}'),
                        onTap: onConfirmDelete,
                        child: Container(
                          height: 28,
                          padding: const EdgeInsets.symmetric(horizontal: 10),
                          alignment: Alignment.center,
                          decoration: BoxDecoration(
                            color: c.danger,
                            borderRadius: BorderRadius.circular(Rd.button),
                          ),
                          child: Text(
                            l.commonDelete,
                            style: const TextStyle(
                              fontSize: Fs.small,
                              fontWeight: Fw.medium,
                              color: Colors.white,
                            ),
                          ),
                        ),
                      ),
                      const SizedBox(width: 2),
                      _iconAction(
                        key: Key('snippet-delete-cancel-${item.id}'),
                        icon: Reicons.close,
                        label: l.commonCancel,
                        color: c.muted,
                        onTap: onCancelDelete,
                      ),
                    ] else if (managing) ...[
                      _iconAction(
                        key: Key('snippet-pin-${item.id}'),
                        icon: Reicons.pin,
                        label: item.pinned ? l.snippetsUnpin : l.snippetsPin,
                        color: item.pinned ? c.accent : c.muted,
                        onTap: onPin,
                      ),
                      if (canMoveUp)
                        _iconAction(
                          key: Key('snippet-up-${item.id}'),
                          icon: Reicons.chevronUp,
                          label: l.snippetsMoveUp,
                          color: c.muted,
                          onTap: onMoveUp,
                        ),
                      if (canMoveDown)
                        _iconAction(
                          key: Key('snippet-down-${item.id}'),
                          icon: Reicons.chevronDown,
                          label: l.snippetsMoveDown,
                          color: c.muted,
                          onTap: onMoveDown,
                        ),
                      _iconAction(
                        key: Key('snippet-edit-${item.id}'),
                        icon: Reicons.edit,
                        label: l.snippetsEdit,
                        color: c.muted,
                        onTap: onEdit,
                      ),
                      _iconAction(
                        key: Key('snippet-delete-${item.id}'),
                        icon: Reicons.trash,
                        label: l.snippetsDelete,
                        color: c.danger,
                        onTap: onRequestDelete,
                      ),
                    ] else ...[
                      _iconAction(
                        key: Key('snippet-insert-${item.id}'),
                        icon: Reicons.input,
                        label: l.snippetsInsert,
                        color: c.muted,
                        onTap: onInsert,
                      ),
                      if (allowSend)
                        _iconAction(
                          key: Key('snippet-send-${item.id}'),
                          icon: Reicons.send,
                          label: l.snippetsSend,
                          color: c.accent,
                          onTap: onSend,
                        ),
                    ],
                  ],
                ),
              ),
            ),
            if (!last)
              Padding(
                padding: const EdgeInsets.only(left: 14),
                child: Divider(height: 1, thickness: 1, color: c.line),
              ),
          ],
        ),
      ),
    );
  }
}

class _SnippetEditorSheet extends StatefulWidget {
  const _SnippetEditorSheet({required this.model, this.item});

  final PosseAppModel model;
  final PromptSnippet? item;

  @override
  State<_SnippetEditorSheet> createState() => _SnippetEditorSheetState();
}

class _SnippetEditorSheetState extends State<_SnippetEditorSheet> {
  late final TextEditingController _title;
  late final TextEditingController _body;
  late bool _pinned;
  var _saving = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _title = TextEditingController(text: widget.item?.title ?? '');
    _body = TextEditingController(text: widget.item?.text ?? '');
    _pinned = widget.item?.pinned ?? false;
  }

  @override
  void dispose() {
    _title.dispose();
    _body.dispose();
    super.dispose();
  }

  Future<void> _save() async {
    final text = _body.text.trim();
    if (text.isEmpty || _saving) return;
    setState(() {
      _saving = true;
      _error = null;
    });
    try {
      await widget.model.saveSnippet(
        id: widget.item?.id ?? '',
        title: _title.text.trim(),
        text: text,
        pinned: _pinned,
      );
      if (mounted) Navigator.of(context).pop(true);
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _saving = false;
        _error = e.toString();
      });
    }
  }

  Future<void> _delete() async {
    final item = widget.item;
    if (item == null || _saving) return;
    final l = context.l10n;
    final ok = await showPosseConfirm(
      context,
      title: l.snippetsDeleteConfirmTitle,
      body: l.snippetsDeleteConfirmBody(item.displayTitle),
      confirm: l.commonDelete,
      tone: ConfirmTone.danger,
    );
    if (!ok || !mounted) return;
    setState(() {
      _saving = true;
      _error = null;
    });
    try {
      await widget.model.deleteSnippet(item.id);
      if (mounted) Navigator.of(context).pop(true);
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _saving = false;
        _error = e.toString();
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final keyboard = MediaQuery.viewInsetsOf(context).bottom;
    final safeBottom = keyboard > 0 ? 0.0 : MediaQuery.paddingOf(context).bottom;
    final canSave = _body.text.trim().isNotEmpty && !_saving;

    return Padding(
      padding: EdgeInsets.only(bottom: keyboard),
      child: SingleChildScrollView(
        padding: EdgeInsets.fromLTRB(20, 0, 20, 20 + safeBottom),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Text(
              widget.item == null ? l.snippetsNew : l.snippetsEdit,
              style: TextStyle(
                fontSize: Fs.title,
                fontWeight: Fw.bold,
                color: c.text,
              ),
            ),
            const SizedBox(height: 16),
            if (_error != null) ...[
              Container(
                padding: const EdgeInsets.symmetric(
                  horizontal: 12,
                  vertical: 8,
                ),
                decoration: BoxDecoration(
                  color: c.soft(c.danger),
                  borderRadius: BorderRadius.circular(Rd.input),
                ),
                child: Text(
                  _error!,
                  style: TextStyle(fontSize: Fs.small, color: c.danger),
                ),
              ),
              const SizedBox(height: 12),
            ],
            Text(
              l.snippetsTitleLabel,
              style: TextStyle(fontSize: Fs.small, color: c.muted),
            ),
            const SizedBox(height: 6),
            TextField(
              key: const Key('snippets-editor-title'),
              controller: _title,
              style: TextStyle(fontSize: Fs.body, color: c.text),
              decoration: InputDecoration(hintText: l.snippetsTitleHint),
            ),
            const SizedBox(height: 16),
            Text(
              l.snippetsBodyLabel,
              style: TextStyle(fontSize: Fs.small, color: c.muted),
            ),
            const SizedBox(height: 6),
            TextField(
              key: const Key('snippets-editor-body'),
              controller: _body,
              minLines: 4,
              maxLines: 8,
              onChanged: (_) => setState(() {}),
              style: TextStyle(
                fontSize: Fs.body,
                height: Lh.body,
                color: c.text,
              ),
              decoration: InputDecoration(hintText: l.snippetsBodyHint),
            ),
            const SizedBox(height: 10),
            InkWell(
              borderRadius: BorderRadius.circular(Rd.button),
              onTap: _saving ? null : () => setState(() => _pinned = !_pinned),
              child: Padding(
                padding: const EdgeInsets.symmetric(vertical: 6),
                child: Row(
                  children: [
                    Expanded(
                      child: Text(
                        l.snippetsPinToggle,
                        style: TextStyle(fontSize: Fs.body, color: c.text),
                      ),
                    ),
                    PosseSwitch(
                      key: const Key('snippets-editor-pin'),
                      value: _pinned,
                      onChanged: _saving
                          ? (_) {}
                          : (v) => setState(() => _pinned = v),
                    ),
                  ],
                ),
              ),
            ),
            const SizedBox(height: 20),
            FilledButton(
              key: const Key('snippets-editor-save'),
              onPressed: canSave ? _save : null,
              child: Text(l.commonSave),
            ),
            if (widget.item != null) ...[
              const SizedBox(height: 8),
              TextButton(
                style: TextButton.styleFrom(
                  backgroundColor: Colors.transparent,
                  foregroundColor: c.danger,
                ),
                onPressed: _saving ? null : () => unawaited(_delete()),
                child: Text(l.snippetsDelete),
              ),
            ],
          ],
        ),
      ),
    );
  }
}
