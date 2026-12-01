import 'dart:async';

import 'package:flutter/material.dart';

import '../l10n/l10n.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import 'key_bar.dart' show deskModHold;
import 'mods.dart';
import 'wire.dart' show deskShortcutTooltip, deskSpaceLabel;

/// 操控台展示内置 Mac 键盘所需的最低下半屏可用高度（保证触控板仍有约 110 pt）。
const deskLaptopMinKeyboardHeight = 280.0;

const _topBarHeightNormal = 36.0;
const _topBarHeightTight = 32.0;
const _minTrackpadHeight = 110.0;
const _keyRowHeightMin = 22.0;
const _keyRowHeightMax = 40.0;
const _controlMinWidth = 36.0;
const _ansiTotalUnits = 14.5;

class _CharKey {
  const _CharKey(this.base, this.shifted, {this.isLetter = false});

  final String base;
  final String shifted;
  final bool isLetter;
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
  _CharKey('q', 'Q', isLetter: true),
  _CharKey('w', 'W', isLetter: true),
  _CharKey('e', 'E', isLetter: true),
  _CharKey('r', 'R', isLetter: true),
  _CharKey('t', 'T', isLetter: true),
  _CharKey('y', 'Y', isLetter: true),
  _CharKey('u', 'U', isLetter: true),
  _CharKey('i', 'I', isLetter: true),
  _CharKey('o', 'O', isLetter: true),
  _CharKey('p', 'P', isLetter: true),
  _CharKey('[', '{'),
  _CharKey(']', '}'),
  _CharKey(r'\', '|'),
];

const _rowHome = [
  _CharKey('a', 'A', isLetter: true),
  _CharKey('s', 'S', isLetter: true),
  _CharKey('d', 'D', isLetter: true),
  _CharKey('f', 'F', isLetter: true),
  _CharKey('g', 'G', isLetter: true),
  _CharKey('h', 'H', isLetter: true),
  _CharKey('j', 'J', isLetter: true),
  _CharKey('k', 'K', isLetter: true),
  _CharKey('l', 'L', isLetter: true),
  _CharKey(';', ':'),
  _CharKey("'", '"'),
];

const _rowBottom = [
  _CharKey('z', 'Z', isLetter: true),
  _CharKey('x', 'X', isLetter: true),
  _CharKey('c', 'C', isLetter: true),
  _CharKey('v', 'V', isLetter: true),
  _CharKey('b', 'B', isLetter: true),
  _CharKey('n', 'N', isLetter: true),
  _CharKey('m', 'M', isLetter: true),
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

/// 内置 Mac 键盘展开时，顶排仅放不与主键盘重复的功能/系统快捷键。
const _deckUtilityKeys = [
  'Esc',
  'ForwardDelete',
  'switchInput',
  'spaceLeft',
  'spaceRight',
  'missionControl',
  'switchApp',
  'spotlight',
  'appWindows',
];

/// 收起内置键盘（大触控板或系统软键盘）时，顶排补回常用导航与修饰键。
const _deckCollapsedActionKeys = [
  'Esc',
  'Tab',
  '←',
  '↓',
  '↑',
  '→',
  'switchInput',
  'spaceLeft',
  'spaceRight',
  'missionControl',
  'switchApp',
  'spotlight',
  'appWindows',
];

/// 横向半折（笔记本姿态）的下半屏操控台：
/// 顶排功能条 + 中段按真实 14.5u MacBook ANSI 排布的 5 排键盘 + 底段独立矩形触控板。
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
            final maxW = constraints.maxWidth;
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
                    child: _buildControlBar(
                      c,
                      l,
                      showKeyboard: showKeyboard,
                      compactToggle: maxW < 420,
                    ),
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

  Widget _buildControlBar(
    PosseColors c,
    AppLocalizations l, {
    required bool showKeyboard,
    required bool compactToggle,
  }) {
    final actions = showKeyboard ? _deckUtilityKeys : _deckCollapsedActionKeys;
    return Row(
      children: [
        Expanded(
          child: SingleChildScrollView(
            scrollDirection: Axis.horizontal,
            child: Row(
              children: [
                if (!showKeyboard) ...[
                  for (var i = 0; i < _deckModOrder.length; i++) ...[
                    if (i > 0) const SizedBox(width: 4),
                    _DeckModButton(
                      buttonKey: Key(
                        'desk-laptop-mod-${_deckModOrder[i].name}',
                      ),
                      label: deskModMark[_deckModOrder[i]]!,
                      mode: mods.mode(_deckModOrder[i]),
                      onTap: () => onModTap(_deckModOrder[i]),
                      onLock: () => onModLock(_deckModOrder[i]),
                    ),
                  ],
                  const SizedBox(width: 6),
                ],
                for (var i = 0; i < actions.length; i++) ...[
                  if (i > 0) const SizedBox(width: 4),
                  _DeckChipButton(
                    buttonKey: actions[i] == 'ForwardDelete'
                        ? const Key('desk-laptop-key-forward-delete')
                        : Key('desk-laptop-action-${actions[i]}'),
                    label: actions[i] == 'ForwardDelete'
                        ? '⌦'
                        : deskSpaceLabel(l, actions[i]),
                    tooltip: actions[i] == 'ForwardDelete'
                        ? l.deskLaptopForwardDelete
                        : deskShortcutTooltip(l, actions[i]),
                    onTap: () => onKey(actions[i]),
                  ),
                ],
              ],
            ),
          ),
        ),
        const SizedBox(width: 6),
        _DeckIconToggle(
          buttonKey: const Key('desk-laptop-ime'),
          icon: systemKeyboardUp ? Reicons.keyboardHide : Reicons.keyboard,
          label: compactToggle ? null : l.deskLaptopSystemKeyboard,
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
    final gap = rowGap == 2.0
        ? const SizedBox(height: 2)
        : const SizedBox(height: 4);

    return LayoutBuilder(
      builder: (context, constraints) {
        final availW = constraints.maxWidth;
        final colGap = availW < 460 ? 2.0 : 4.0;
        final colSpacer = colGap == 2.0
            ? const SizedBox(width: 2)
            : const SizedBox(width: 4);
        // 真实 MacBook ANSI 14.5u 网格：pitch = (W + g) / 14.5，任意 k u 键宽 k*pitch - g。
        // 每行最后一个键交由 Expanded 吸收浮点尾差，所有 1u 字符键跨行等宽并保持 0.5u/0.25u/0.5u 错位。
        final pitch = (availW + colGap) / _ansiTotalUnits;
        double keyW(double units) =>
            (units * pitch - colGap).clamp(0.0, availW);

        Widget sizedCell(double units, Widget child, {bool fillLast = false}) {
          if (fillLast) return Expanded(child: child);
          return SizedBox(width: keyW(units), child: child);
        }

        Widget charKey(_CharKey spec, {bool fillLast = false}) {
          final showDual = !spec.isLetter && rowHeight >= 32;
          return sizedCell(
            1.0,
            _DeckKeyCap(
              keyCapKey: Key('desk-laptop-key-${spec.base}'),
              label: shifted ? spec.shifted : spec.base,
              secondaryLabel: showDual
                  ? (shifted ? spec.base : spec.shifted)
                  : null,
              largeLabel: spec.isLetter && rowHeight >= 32,
              height: rowHeight,
              color: c.raised,
              borderColor: c.line,
              textColor: c.text,
              secondaryColor: c.faint,
              onTap: () => onChar(spec.base, spec.shifted),
            ),
            fillLast: fillLast,
          );
        }

        Widget actionKey({
          required Key keyCapKey,
          required String label,
          required String tooltip,
          required double units,
          required VoidCallback onTap,
          bool fillLast = false,
          Color? fillColor,
          Color? inkColor,
        }) {
          return sizedCell(
            units,
            Tooltip(
              message: tooltip,
              child: _DeckKeyCap(
                keyCapKey: keyCapKey,
                label: label,
                height: rowHeight,
                color: fillColor ?? c.fill,
                borderColor: c.line,
                textColor: inkColor ?? c.text,
                onTap: onTap,
              ),
            ),
            fillLast: fillLast,
          );
        }

        Widget modKey({
          required Key buttonKey,
          required DeskMod mod,
          required double units,
          bool fillLast = false,
        }) {
          return sizedCell(
            units,
            _DeckModButton(
              buttonKey: buttonKey,
              label: deskModMark[mod]!,
              mode: mods.mode(mod),
              height: rowHeight,
              compactRadius: true,
              bordered: true,
              onTap: () => onModTap(mod),
              onLock: () => onModLock(mod),
            ),
            fillLast: fillLast,
          );
        }

        Widget row(List<Widget> cells) {
          return Row(
            children: [
              for (var i = 0; i < cells.length; i++) ...[
                if (i > 0) colSpacer,
                cells[i],
              ],
            ],
          );
        }

        final arrowHalfH = ((rowHeight - 2) / 2).clamp(10.0, rowHeight);

        return Column(
          key: const Key('desk-laptop-keyboard'),
          mainAxisSize: MainAxisSize.min,
          children: [
            // 第 1 排：数字与符号 + ⌫（13 × 1u + 1.5u = 14.5u）
            row([
              for (final spec in _rowDigits) charKey(spec),
              actionKey(
                keyCapKey: const Key('desk-laptop-key-backspace'),
                label: '⌫',
                tooltip: l.deskLaptopBackspace,
                units: 1.5,
                fillLast: true,
                onTap: onBackspace,
              ),
            ]),
            gap,
            // 第 2 排：⇥ Tab + QWERTYUIOP[]\（1.5u + 13 × 1u = 14.5u）
            row([
              actionKey(
                keyCapKey: const Key('desk-laptop-key-tab'),
                label: '⇥',
                tooltip: 'Tab',
                units: 1.5,
                onTap: () => onKey('Tab'),
              ),
              for (var i = 0; i < _rowTop.length; i++)
                charKey(_rowTop[i], fillLast: i == _rowTop.length - 1),
            ]),
            gap,
            // 第 3 排：⇪ CapsLock + ASDFGHJKL;' + ⏎ Return（1.75u + 11 × 1u + 1.75u = 14.5u）
            row([
              actionKey(
                keyCapKey: const Key('desk-laptop-key-capslock'),
                label: '⇪',
                tooltip: l.deskLaptopCapsLock,
                units: 1.75,
                onTap: () => onKey('CapsLock'),
              ),
              for (final spec in _rowHome) charKey(spec),
              actionKey(
                keyCapKey: const Key('desk-laptop-key-return'),
                label: '⏎',
                tooltip: l.deskLaptopReturn,
                units: 1.75,
                fillLast: true,
                onTap: () => onKey('Enter'),
              ),
            ]),
            gap,
            // 第 4 排：左 ⇧ + ZXCVBNM,./ + 右 ⇧（2.25u + 10 × 1u + 2.25u = 14.5u）
            row([
              modKey(
                buttonKey: const Key('desk-laptop-key-shift'),
                mod: DeskMod.shift,
                units: 2.25,
              ),
              for (final spec in _rowBottom) charKey(spec),
              modKey(
                buttonKey: const Key('desk-laptop-key-shift-right'),
                mod: DeskMod.shift,
                units: 2.25,
                fillLast: true,
              ),
            ]),
            gap,
            // 第 5 排：🌐 ⌃ ⌥ ⌘ Space ⌘ ⌥ ← ↑/↓ →（1+1+1+1.25+5+1.25+1+1+1+1 = 14.5u）
            row([
              sizedCell(
                1.0,
                Tooltip(
                  message: l.deskShortcutSwitchInputTip,
                  child: _DeckKeyCap(
                    keyCapKey: const Key('desk-laptop-key-input-source'),
                    icon: Reicons.globe,
                    height: rowHeight,
                    color: c.fill,
                    borderColor: c.line,
                    textColor: c.text,
                    onTap: () => onKey('switchInput'),
                  ),
                ),
              ),
              modKey(
                buttonKey: const Key('desk-laptop-mod-control'),
                mod: DeskMod.control,
                units: 1.0,
              ),
              modKey(
                buttonKey: const Key('desk-laptop-mod-option'),
                mod: DeskMod.option,
                units: 1.0,
              ),
              modKey(
                buttonKey: const Key('desk-laptop-mod-command'),
                mod: DeskMod.command,
                units: 1.25,
              ),
              actionKey(
                keyCapKey: const Key('desk-laptop-key-space'),
                label: l.deskLaptopSpace,
                tooltip: l.deskLaptopSpace,
                units: 5.0,
                fillColor: c.raised,
                inkColor: c.muted,
                onTap: () => onKey('Space'),
              ),
              modKey(
                buttonKey: const Key('desk-laptop-mod-command-right'),
                mod: DeskMod.command,
                units: 1.25,
              ),
              modKey(
                buttonKey: const Key('desk-laptop-mod-option-right'),
                mod: DeskMod.option,
                units: 1.0,
              ),
              actionKey(
                keyCapKey: const Key('desk-laptop-key-left'),
                label: '←',
                tooltip: '←',
                units: 1.0,
                onTap: () => onKey('←'),
              ),
              sizedCell(
                1.0,
                SizedBox(
                  height: rowHeight,
                  child: Column(
                    mainAxisAlignment: MainAxisAlignment.spaceBetween,
                    children: [
                      _DeckKeyCap(
                        keyCapKey: const Key('desk-laptop-key-up'),
                        label: '↑',
                        compactFont: true,
                        height: arrowHalfH,
                        color: c.fill,
                        borderColor: c.line,
                        textColor: c.text,
                        onTap: () => onKey('↑'),
                      ),
                      _DeckKeyCap(
                        keyCapKey: const Key('desk-laptop-key-down'),
                        label: '↓',
                        compactFont: true,
                        height: arrowHalfH,
                        color: c.fill,
                        borderColor: c.line,
                        textColor: c.text,
                        onTap: () => onKey('↓'),
                      ),
                    ],
                  ),
                ),
              ),
              actionKey(
                keyCapKey: const Key('desk-laptop-key-right'),
                label: '→',
                tooltip: '→',
                units: 1.0,
                fillLast: true,
                onTap: () => onKey('→'),
              ),
            ]),
          ],
        );
      },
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
    this.label,
    this.secondaryLabel,
    this.icon,
    this.largeLabel = false,
    this.compactFont = false,
    required this.height,
    required this.color,
    required this.borderColor,
    required this.textColor,
    this.secondaryColor,
    required this.onTap,
  });

  final Key keyCapKey;
  final String? label;
  final String? secondaryLabel;
  final ReiconData? icon;
  final bool largeLabel;
  final bool compactFont;
  final double height;
  final Color color;
  final Color borderColor;
  final Color textColor;
  final Color? secondaryColor;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    Widget body;
    if (icon case final iconData?) {
      body = Center(
        child: ReiconView(
          iconData,
          size: height < 28 ? Ic.inline : Ic.small,
          color: textColor,
        ),
      );
    } else if (secondaryLabel case final secondary?) {
      body = Padding(
        padding: const EdgeInsets.symmetric(horizontal: 2, vertical: 2),
        child: FittedBox(
          fit: BoxFit.scaleDown,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            mainAxisAlignment: MainAxisAlignment.center,
            children: [
              Text(
                secondary,
                maxLines: 1,
                softWrap: false,
                style: TextStyle(
                  fontSize: Fs.tiny,
                  color: secondaryColor ?? textColor,
                ),
              ),
              Text(
                label ?? '',
                maxLines: 1,
                softWrap: false,
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: Fw.medium,
                  color: textColor,
                ),
              ),
            ],
          ),
        ),
      );
    } else {
      body = Center(
        child: Text(
          label ?? '',
          maxLines: 1,
          softWrap: false,
          style: TextStyle(
            fontSize: compactFont
                ? Fs.tiny
                : largeLabel
                ? Fs.body
                : Fs.small,
            fontWeight: Fw.medium,
            color: textColor,
          ),
        ),
      );
    }

    return Material(
      color: color,
      shape: RoundedRectangleBorder(
        borderRadius: BorderRadius.circular(Rd.small),
        side: BorderSide(color: borderColor),
      ),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        key: keyCapKey,
        onTap: onTap,
        child: SizedBox(height: height, child: body),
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
    this.label,
  });

  final Key buttonKey;
  final ReiconData icon;
  final String? label;
  final String tooltip;
  final bool active;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final ink = active ? c.accent : c.text;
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
            child: label == null
                ? ReiconView(icon, size: Ic.medium, color: ink)
                : Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      ReiconView(icon, size: Ic.small, color: ink),
                      const SizedBox(width: 4),
                      Text(
                        label!,
                        maxLines: 1,
                        softWrap: false,
                        style: TextStyle(
                          fontSize: Fs.small,
                          fontWeight: Fw.medium,
                          color: ink,
                        ),
                      ),
                    ],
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
    this.bordered = false,
  });

  final Key buttonKey;
  final String label;
  final DeskModMode mode;
  final VoidCallback onTap;
  final VoidCallback onLock;
  final double? height;
  final bool compactRadius;
  final bool bordered;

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
      shape: RoundedRectangleBorder(
        borderRadius: BorderRadius.circular(radius),
        side: widget.bordered
            ? BorderSide(color: locked ? c.accent : c.line)
            : BorderSide.none,
      ),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        key: widget.buttonKey,
        onTapDown: _down,
        onTapUp: _up,
        onTapCancel: _cancel,
        child: Container(
          height: widget.height,
          constraints: widget.bordered
              ? null
              : const BoxConstraints(minWidth: _controlMinWidth),
          padding: EdgeInsets.symmetric(horizontal: widget.bordered ? 2 : 8),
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
