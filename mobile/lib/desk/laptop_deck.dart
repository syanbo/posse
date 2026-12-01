import 'dart:async';

import 'package:flutter/material.dart';

import '../l10n/l10n.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import 'key_bar.dart' show deskModHold;
import 'mods.dart';
import 'wire.dart' show deskShortcutTooltip, deskSpaceLabel;

/// 操控台展示内置紧凑键盘所需的最低下半屏可用高度（保证触控板仍有约 110 pt）。
const deskLaptopMinKeyboardHeight = 280.0;

const _topBarHeightNormal = 36.0;
const _topBarHeightTight = 32.0;
const _minTrackpadHeight = 110.0;
const _keyRowHeightMin = 22.0;
const _keyRowHeightMax = 36.0;
const _controlMinWidth = 36.0;

class _CharKey {
  const _CharKey(this.base, this.shifted);

  final String base;
  final String shifted;
}

const _rowDigits = [
  _CharKey('`', '~'),
  _CharKey('1', '!'),
  _CharKey('2', '@'),
  _CharKey('3', '#'),
  _CharKey('4', r'$'),
  _CharKey('5', '%'),
  _CharKey('6', '^'),
  _CharKey('7', '&'),
  _CharKey('8', '*'),
  _CharKey('9', '('),
  _CharKey('0', ')'),
  _CharKey('-', '_'),
  _CharKey('=', '+'),
];

const _rowTop = [
  _CharKey('q', 'Q'),
  _CharKey('w', 'W'),
  _CharKey('e', 'E'),
  _CharKey('r', 'R'),
  _CharKey('t', 'T'),
  _CharKey('y', 'Y'),
  _CharKey('u', 'U'),
  _CharKey('i', 'I'),
  _CharKey('o', 'O'),
  _CharKey('p', 'P'),
  _CharKey('[', '{'),
  _CharKey(']', '}'),
  _CharKey(r'\', '|'),
];

const _rowHome = [
  _CharKey('a', 'A'),
  _CharKey('s', 'S'),
  _CharKey('d', 'D'),
  _CharKey('f', 'F'),
  _CharKey('g', 'G'),
  _CharKey('h', 'H'),
  _CharKey('j', 'J'),
  _CharKey('k', 'K'),
  _CharKey('l', 'L'),
  _CharKey(';', ':'),
  _CharKey("'", '"'),
];

const _rowBottom = [
  _CharKey('z', 'Z'),
  _CharKey('x', 'X'),
  _CharKey('c', 'C'),
  _CharKey('v', 'V'),
  _CharKey('b', 'B'),
  _CharKey('n', 'N'),
  _CharKey('m', 'M'),
  _CharKey(',', '<'),
  _CharKey('.', '>'),
  _CharKey('/', '?'),
];

const _deckModOrder = [
  DeskMod.control,
  DeskMod.option,
  DeskMod.shift,
  DeskMod.command,
];

const _deckActionKeys = [
  'Esc',
  'Tab',
  '←',
  '↓',
  '↑',
  '→',
  'spaceLeft',
  'spaceRight',
  'missionControl',
  'switchApp',
  'spotlight',
  'appWindows',
];

/// 横向半折（笔记本姿态）的下半屏操控台：
/// 顶排控制条 + 中段内置紧凑 Mac 键盘（可切换系统键盘或大触控板收起） + 底段独立矩形触控板。
class DeskLaptopDeck extends StatelessWidget {
  const DeskLaptopDeck({
    super.key,
    required this.mods,
    required this.systemKeyboardUp,
    required this.systemKeyboardVisible,
    required this.padOnly,
    required this.onToggleSystemKeyboard,
    required this.onTogglePadOnly,
    required this.onKey,
    required this.onBackspace,
    required this.onChar,
    required this.onModTap,
    required this.onModLock,
    required this.onPadDown,
    required this.onPadMove,
    required this.onPadUp,
    required this.onPadCancel,
    this.bottomSafePadding = 0,
  });

  final DeskMods mods;
  final bool systemKeyboardUp;
  final bool systemKeyboardVisible;
  final bool padOnly;
  final VoidCallback onToggleSystemKeyboard;
  final VoidCallback onTogglePadOnly;
  final void Function(String key) onKey;
  final VoidCallback onBackspace;
  final void Function(String base, String shifted) onChar;
  final void Function(DeskMod mod) onModTap;
  final void Function(DeskMod mod) onModLock;
  final void Function(PointerDownEvent event) onPadDown;
  final void Function(PointerMoveEvent event) onPadMove;
  final void Function(PointerUpEvent event) onPadUp;
  final void Function(PointerCancelEvent event) onPadCancel;
  final double bottomSafePadding;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final shifted = mods.mode(DeskMod.shift) != DeskModMode.off;

    return Container(
      key: const Key('desk-laptop-deck'),
      decoration: BoxDecoration(
        color: c.band,
        border: Border(top: BorderSide(color: c.line)),
      ),
      child: Padding(
        padding: EdgeInsets.only(bottom: bottomSafePadding),
        child: LayoutBuilder(
          builder: (context, constraints) {
            final maxH = constraints.maxHeight;
            final tight = maxH < 320;
            final outerV = tight ? 4.0 : 6.0;
            final sectionGap = tight ? 6.0 : 8.0;
            final topBarH = tight ? _topBarHeightTight : _topBarHeightNormal;
            final rowGap = tight ? 2.0 : 4.0;

            final showKeyboard =
                !padOnly &&
                !systemKeyboardVisible &&
                maxH >= deskLaptopMinKeyboardHeight;

            final double keyRowH;
            if (showKeyboard) {
              final budget =
                  maxH -
                  outerV * 2 -
                  topBarH -
                  sectionGap * 2 -
                  _minTrackpadHeight -
                  rowGap * 4;
              keyRowH = (budget / 5).clamp(_keyRowHeightMin, _keyRowHeightMax);
            } else {
              keyRowH = 0;
            }

            final showTrackpad = maxH >= topBarH + outerV * 2 + 24;

            return Padding(
              padding: EdgeInsets.symmetric(horizontal: 8, vertical: outerV),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  SizedBox(
                    height: topBarH,
                    child: _buildControlBar(c, l),
                  ),
                  if (showKeyboard) ...[
                    SizedBox(height: tight ? 6 : 8),
                    _buildKeyboard(
                      c,
                      l,
                      shifted: shifted,
                      rowHeight: keyRowH,
                      rowGap: rowGap,
                    ),
                  ],
                  if (showTrackpad) ...[
                    SizedBox(height: tight ? 6 : 8),
                    Expanded(child: _buildTrackpad(c, l)),
                  ],
                ],
              ),
            );
          },
        ),
      ),
    );
  }

  Widget _buildControlBar(PosseColors c, AppLocalizations l) {
    return Row(
      children: [
        Expanded(
          child: SingleChildScrollView(
            scrollDirection: Axis.horizontal,
            child: Row(
              children: [
                for (var i = 0; i < _deckModOrder.length; i++) ...[
                  if (i > 0) const SizedBox(width: 4),
                  _DeckModButton(
                    buttonKey: Key('desk-laptop-mod-${_deckModOrder[i].name}'),
                    label: deskModMark[_deckModOrder[i]]!,
                    mode: mods.mode(_deckModOrder[i]),
                    onTap: () => onModTap(_deckModOrder[i]),
                    onLock: () => onModLock(_deckModOrder[i]),
                  ),
                ],
                const SizedBox(width: 6),
                for (var i = 0; i < _deckActionKeys.length; i++) ...[
                  if (i > 0) const SizedBox(width: 4),
                  _DeckChipButton(
                    buttonKey: Key('desk-laptop-action-${_deckActionKeys[i]}'),
                    label: deskSpaceLabel(l, _deckActionKeys[i]),
                    tooltip: deskShortcutTooltip(l, _deckActionKeys[i]),
                    onTap: () => onKey(_deckActionKeys[i]),
                  ),
                ],
              ],
            ),
          ),
        ),
        const SizedBox(width: 6),
        _DeckIconToggle(
          buttonKey: const Key('desk-laptop-ime'),
          icon: systemKeyboardUp ? Reicons.keyboardHide : Reicons.globe,
          tooltip: l.deskLaptopSystemKeyboard,
          active: systemKeyboardUp,
          onTap: onToggleSystemKeyboard,
        ),
        const SizedBox(width: 4),
        _DeckIconToggle(
          buttonKey: const Key('desk-laptop-pad-only'),
          icon: padOnly ? Reicons.keyboard : Reicons.touch,
          tooltip: padOnly ? l.deskLaptopShowKeyboard : l.deskLaptopPadOnly,
          active: padOnly,
          onTap: onTogglePadOnly,
        ),
      ],
    );
  }

  Widget _buildKeyboard(
    PosseColors c,
    AppLocalizations l, {
    required bool shifted,
    required double rowHeight,
    required double rowGap,
  }) {
    final gap = rowGap == 2.0 ? const SizedBox(height: 2) : const SizedBox(height: 4);
    final colGap = const SizedBox(width: 4);

    Widget charKey(_CharKey spec) {
      final label = shifted ? spec.shifted : spec.base;
      return Expanded(
        flex: 10,
        child: _DeckKeyCap(
          keyCapKey: Key('desk-laptop-key-${spec.base}'),
          label: label,
          height: rowHeight,
          color: c.raised,
          textColor: c.text,
          onTap: () => onChar(spec.base, spec.shifted),
        ),
      );
    }

    Widget actionKey({
      required Key keyCapKey,
      required String label,
      required String tooltip,
      required int flex,
      required VoidCallback onTap,
    }) {
      return Expanded(
        flex: flex,
        child: Tooltip(
          message: tooltip,
          child: _DeckKeyCap(
            keyCapKey: keyCapKey,
            label: label,
            height: rowHeight,
            color: c.fill,
            textColor: c.text,
            onTap: onTap,
          ),
        ),
      );
    }

    Widget row(List<Widget> cells) {
      return Row(
        children: [
          for (var i = 0; i < cells.length; i++) ...[
            if (i > 0) colGap,
            cells[i],
          ],
        ],
      );
    }

    return Column(
      key: const Key('desk-laptop-keyboard'),
      mainAxisSize: MainAxisSize.min,
      children: [
        row([
          for (final spec in _rowDigits) charKey(spec),
          actionKey(
            keyCapKey: const Key('desk-laptop-key-backspace'),
            label: '⌫',
            tooltip: l.deskLaptopBackspace,
            flex: 15,
            onTap: onBackspace,
          ),
        ]),
        gap,
        row([
          for (final spec in _rowTop) charKey(spec),
          actionKey(
            keyCapKey: const Key('desk-laptop-key-forward-delete'),
            label: '⌦',
            tooltip: l.deskLaptopForwardDelete,
            flex: 13,
            onTap: () => onKey('ForwardDelete'),
          ),
        ]),
        gap,
        row([
          for (final spec in _rowHome) charKey(spec),
          actionKey(
            keyCapKey: const Key('desk-laptop-key-return'),
            label: '⏎',
            tooltip: l.deskLaptopReturn,
            flex: 18,
            onTap: () => onKey('Enter'),
          ),
        ]),
        gap,
        row([
          Expanded(
            flex: 15,
            child: _DeckModButton(
              buttonKey: const Key('desk-laptop-key-shift'),
              label: deskModMark[DeskMod.shift]!,
              mode: mods.mode(DeskMod.shift),
              height: rowHeight,
              compactRadius: true,
              onTap: () => onModTap(DeskMod.shift),
              onLock: () => onModLock(DeskMod.shift),
            ),
          ),
          for (final spec in _rowBottom) charKey(spec),
        ]),
        gap,
        Row(
          children: [
            const Spacer(flex: 2),
            Expanded(
              flex: 8,
              child: _DeckKeyCap(
                keyCapKey: const Key('desk-laptop-key-space'),
                label: l.deskLaptopSpace,
                height: rowHeight,
                color: c.raised,
                textColor: c.muted,
                onTap: () => onKey('Space'),
              ),
            ),
            const Spacer(flex: 2),
          ],
        ),
      ],
    );
  }

  Widget _buildTrackpad(PosseColors c, AppLocalizations l) {
    return LayoutBuilder(
      builder: (context, constraints) {
        final showLabel = constraints.maxHeight >= 32;
        return DecoratedBox(
          key: const Key('desk-laptop-trackpad'),
          decoration: BoxDecoration(
            color: c.card,
            borderRadius: BorderRadius.circular(Rd.card),
            border: Border.all(color: c.line),
          ),
          child: ClipRRect(
            borderRadius: BorderRadius.circular(Rd.card),
            child: Stack(
              fit: StackFit.expand,
              children: [
                if (showLabel)
                  IgnorePointer(
                    child: Align(
                      alignment: Alignment.bottomRight,
                      child: Padding(
                        padding: const EdgeInsets.symmetric(
                          horizontal: 10,
                          vertical: 6,
                        ),
                        child: Row(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            ReiconView(
                              Reicons.pointer,
                              size: Ic.glyph,
                              color: c.faint,
                            ),
                            const SizedBox(width: 4),
                            Text(
                              l.deskLaptopTrackpad,
                              maxLines: 1,
                              style: TextStyle(
                                fontSize: Fs.tiny,
                                color: c.faint,
                              ),
                            ),
                          ],
                        ),
                      ),
                    ),
                  ),
                Listener(
                  behavior: HitTestBehavior.opaque,
                  onPointerDown: onPadDown,
                  onPointerMove: onPadMove,
                  onPointerUp: onPadUp,
                  onPointerCancel: onPadCancel,
                  child: const SizedBox.expand(),
                ),
              ],
            ),
          ),
        );
      },
    );
  }
}

class _DeckKeyCap extends StatelessWidget {
  const _DeckKeyCap({
    required this.keyCapKey,
    required this.label,
    required this.height,
    required this.color,
    required this.textColor,
    required this.onTap,
  });

  final Key keyCapKey;
  final String label;
  final double height;
  final Color color;
  final Color textColor;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    return Material(
      color: color,
      borderRadius: BorderRadius.circular(Rd.small),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        key: keyCapKey,
        onTap: onTap,
        child: SizedBox(
          height: height,
          child: Center(
            child: Text(
              label,
              maxLines: 1,
              softWrap: false,
              style: TextStyle(
                fontSize: Fs.small,
                fontWeight: Fw.medium,
                color: textColor,
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _DeckChipButton extends StatelessWidget {
  const _DeckChipButton({
    required this.buttonKey,
    required this.label,
    required this.onTap,
    this.tooltip,
  });

  final Key buttonKey;
  final String label;
  final String? tooltip;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final child = Material(
      color: c.fill,
      borderRadius: BorderRadius.circular(Rd.button),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        key: buttonKey,
        onTap: onTap,
        child: Container(
          constraints: const BoxConstraints(minWidth: _controlMinWidth),
          padding: const EdgeInsets.symmetric(horizontal: 8),
          alignment: Alignment.center,
          child: Text(
            label,
            maxLines: 1,
            softWrap: false,
            style: TextStyle(
              fontSize: Fs.small,
              fontWeight: Fw.medium,
              color: c.text,
            ),
          ),
        ),
      ),
    );
    if (tooltip == null) return child;
    return Tooltip(message: tooltip!, child: child);
  }
}

class _DeckIconToggle extends StatelessWidget {
  const _DeckIconToggle({
    required this.buttonKey,
    required this.icon,
    required this.tooltip,
    required this.active,
    required this.onTap,
  });

  final Key buttonKey;
  final ReiconData icon;
  final String tooltip;
  final bool active;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Tooltip(
      message: tooltip,
      child: Material(
        color: active ? c.tint : c.fill,
        borderRadius: BorderRadius.circular(Rd.button),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          key: buttonKey,
          onTap: onTap,
          child: Container(
            constraints: const BoxConstraints(minWidth: _controlMinWidth),
            padding: const EdgeInsets.symmetric(horizontal: 8),
            alignment: Alignment.center,
            child: ReiconView(
              icon,
              size: Ic.medium,
              color: active ? c.accent : c.text,
            ),
          ),
        ),
      ),
    );
  }
}

class _DeckModButton extends StatefulWidget {
  const _DeckModButton({
    required this.buttonKey,
    required this.label,
    required this.mode,
    required this.onTap,
    required this.onLock,
    this.height,
    this.compactRadius = false,
  });

  final Key buttonKey;
  final String label;
  final DeskModMode mode;
  final VoidCallback onTap;
  final VoidCallback onLock;
  final double? height;
  final bool compactRadius;

  @override
  State<_DeckModButton> createState() => _DeckModButtonState();
}

class _DeckModButtonState extends State<_DeckModButton> {
  Timer? _hold;
  var _locked = false;

  @override
  void dispose() {
    _hold?.cancel();
    super.dispose();
  }

  void _down(TapDownDetails _) {
    _locked = false;
    _hold?.cancel();
    _hold = Timer(deskModHold, () {
      _locked = true;
      widget.onLock();
    });
  }

  void _up(TapUpDetails _) {
    final pending = _hold?.isActive ?? false;
    _hold?.cancel();
    if (pending && !_locked) widget.onTap();
  }

  void _cancel() {
    _hold?.cancel();
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final locked = widget.mode == DeskModMode.locked;
    final on = widget.mode != DeskModMode.off;
    final fill = locked ? c.accent : (on ? c.tint : c.fill);
    final ink = locked ? Colors.white : (on ? c.accent : c.text);
    final radius = widget.compactRadius ? Rd.small : Rd.button;
    return Material(
      color: fill,
      borderRadius: BorderRadius.circular(radius),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        key: widget.buttonKey,
        onTapDown: _down,
        onTapUp: _up,
        onTapCancel: _cancel,
        child: Container(
          height: widget.height,
          constraints: const BoxConstraints(minWidth: _controlMinWidth),
          padding: const EdgeInsets.symmetric(horizontal: 8),
          alignment: Alignment.center,
          child: Text(
            widget.label,
            maxLines: 1,
            style: TextStyle(
              fontSize: widget.compactRadius ? Fs.small : Fs.body,
              fontWeight: Fw.medium,
              color: ink,
            ),
          ),
        ),
      ),
    );
  }
}
