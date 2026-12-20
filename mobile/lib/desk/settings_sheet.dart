import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'unlock.dart';

/// 返回 true 时由桌面页显示手势提示，避免提示被设置面板挡住。
Future<bool?> showDeskSettings(
  BuildContext context,
  PosseAppModel model, {
  required Future<void> Function() forgetPasswords,
  bool observeOnly = false,
  ValueChanged<bool>? onObserveOnlyChanged,
  ValueListenable<bool>? shielded,
  Future<bool> Function(bool on)? onShieldChanged,
  VoidCallback? onHideChrome,
}) => showModalBottomSheet<bool>(
  context: context,
  showDragHandle: true,
  isScrollControlled: true,
  useSafeArea: true,
  builder: (_) => _DeskSettings(
    model: model,
    forgetPasswords: forgetPasswords,
    observeOnly: observeOnly,
    onObserveOnlyChanged: onObserveOnlyChanged,
    shielded: shielded,
    onShieldChanged: onShieldChanged,
    onHideChrome: onHideChrome,
  ),
);

class _DeskSettings extends StatefulWidget {
  const _DeskSettings({
    required this.model,
    required this.forgetPasswords,
    required this.observeOnly,
    required this.onObserveOnlyChanged,
    required this.shielded,
    required this.onShieldChanged,
    required this.onHideChrome,
  });

  final PosseAppModel model;
  final Future<void> Function() forgetPasswords;
  final bool observeOnly;
  final ValueChanged<bool>? onObserveOnlyChanged;
  final ValueListenable<bool>? shielded;
  final Future<bool> Function(bool on)? onShieldChanged;
  final VoidCallback? onHideChrome;

  @override
  State<_DeskSettings> createState() => _DeskSettingsState();
}

class _DeskSettingsState extends State<_DeskSettings> {
  final _passwords = const DeskPasswordStore();
  int _count = 0;
  bool _forgetting = false;
  late bool _observeOnly = widget.observeOnly;
  late bool _shieldFallback = widget.shielded?.value ?? false;
  bool _togglingShield = false;
  Object? _shieldError;
  Object? _error;

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    final count = await _passwords.count();
    if (mounted) setState(() => _count = count);
  }

  Future<void> _toggleShield(bool next) async {
    final handler = widget.onShieldChanged;
    if (handler == null || _togglingShield) return;
    setState(() {
      _togglingShield = true;
      _shieldError = null;
    });
    try {
      final actual = await handler(next);
      if (mounted) setState(() => _shieldFallback = actual);
    } catch (error) {
      if (mounted) setState(() => _shieldError = error);
    } finally {
      if (mounted) setState(() => _togglingShield = false);
    }
  }

  Future<void> _forget() async {
    if (_forgetting) return;
    setState(() {
      _forgetting = true;
      _error = null;
    });
    try {
      await widget.forgetPasswords();
      await _load();
    } catch (error) {
      if (mounted) setState(() => _error = error);
    } finally {
      if (mounted) setState(() => _forgetting = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final keyboard = MediaQuery.viewInsetsOf(context).bottom;
    final safeBottom = keyboard > 0 ? 0.0 : MediaQuery.paddingOf(context).bottom;
    return Padding(
      padding: EdgeInsets.only(bottom: keyboard),
      child: SingleChildScrollView(
        padding: EdgeInsets.only(bottom: 12 + safeBottom),
        child: ListenableBuilder(
            listenable: widget.model,
            builder: (context, _) {
              final trackpad = widget.model.settings.deskTrackpad;
              final naturalScroll = widget.model.settings.deskNaturalScroll;
              return Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  Padding(
                    padding: const EdgeInsets.fromLTRB(16, 0, 16, 16),
                    child: Text(
                      l.settingsTitle,
                      style: TextStyle(fontSize: Fs.title, color: c.text),
                    ),
                  ),
                  Section(
                    children: [
                      Padding(
                        padding: const EdgeInsets.all(14),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.stretch,
                          children: [
                            Segmented(
                              key: const Key('desk-mode-segmented'),
                              labels: [
                                l.settingsDeskTrackpad,
                                l.settingsDeskDirect,
                              ],
                              selected: trackpad ? 0 : 1,
                              onChanged: (index) {
                                final next = index == 0;
                                if (next == trackpad) return;
                                widget.model.updateSettings((s) {
                                  s.deskTrackpad = next;
                                  s.deskGesturesSeen = false;
                                });
                              },
                            ),
                            const SizedBox(height: 12),
                            Text(
                              trackpad
                                  ? l.settingsDeskTrackpadNote
                                  : l.settingsDeskDirectNote,
                              style: TextStyle(
                                fontSize: Fs.small,
                                height: Lh.body,
                                color: c.muted,
                              ),
                            ),
                          ],
                        ),
                      ),
                      Padding(
                        padding: const EdgeInsets.all(14),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.stretch,
                          children: [
                            Text(
                              l.settingsDeskScrollTitle,
                              style: TextStyle(
                                fontSize: Fs.body,
                                color: c.text,
                              ),
                            ),
                            const SizedBox(height: 10),
                            Segmented(
                              key: const Key('desk-scroll-segmented'),
                              labels: [
                                l.settingsDeskScrollNatural,
                                l.settingsDeskScrollReverse,
                              ],
                              selected: naturalScroll ? 0 : 1,
                              onChanged: (index) {
                                final next = index == 0;
                                if (next == naturalScroll) return;
                                widget.model.updateSettings(
                                  (s) => s.deskNaturalScroll = next,
                                );
                              },
                            ),
                            const SizedBox(height: 12),
                            Text(
                              naturalScroll
                                  ? l.settingsDeskScrollNaturalNote
                                  : l.settingsDeskScrollReverseNote,
                              style: TextStyle(
                                fontSize: Fs.small,
                                height: Lh.body,
                                color: c.muted,
                              ),
                            ),
                          ],
                        ),
                      ),
                      RowTile(
                        title: Text(l.deskGestureTitle),
                        onTap: () => Navigator.of(context).pop(true),
                      ),
                      if (widget.onObserveOnlyChanged != null)
                        RowTile(
                          chevron: false,
                          title: Text(l.deskObserveTitle),
                          subtitle: Text(l.deskObserveNote),
                          trailing: Switch.adaptive(
                            key: const Key('desk-observe-switch'),
                            value: _observeOnly,
                            onChanged: (value) {
                              setState(() => _observeOnly = value);
                              widget.onObserveOnlyChanged!(value);
                            },
                          ),
                        ),
                      if (widget.onShieldChanged != null)
                        Column(
                          mainAxisSize: MainAxisSize.min,
                          crossAxisAlignment: CrossAxisAlignment.stretch,
                          children: [
                            if (widget.shielded case final listenable?)
                              ValueListenableBuilder<bool>(
                                valueListenable: listenable,
                                builder: (context, value, _) => RowTile(
                                  chevron: false,
                                  title: Text(l.deskShieldTitle),
                                  subtitle: Text(l.deskShieldNote),
                                  trailing: Switch.adaptive(
                                    key: const Key('desk-shield-switch'),
                                    value: value,
                                    onChanged: _togglingShield
                                        ? null
                                        : _toggleShield,
                                  ),
                                ),
                              )
                            else
                              RowTile(
                                chevron: false,
                                title: Text(l.deskShieldTitle),
                                subtitle: Text(l.deskShieldNote),
                                trailing: Switch.adaptive(
                                  key: const Key('desk-shield-switch'),
                                  value: _shieldFallback,
                                  onChanged: _togglingShield
                                      ? null
                                      : _toggleShield,
                                ),
                              ),
                            if (_shieldError case final error?)
                              Padding(
                                padding: const EdgeInsets.fromLTRB(
                                  14,
                                  0,
                                  14,
                                  14,
                                ),
                                child: Text(
                                  friendlyError(error, l),
                                  style: TextStyle(
                                    fontSize: Fs.small,
                                    color: c.danger,
                                  ),
                                ),
                              ),
                          ],
                        ),
                      if (widget.onHideChrome != null)
                        RowTile(
                          key: const Key('desk-settings-hide-chrome'),
                          title: Text(l.deskToolbarHide),
                          subtitle: Text(l.deskToolbarHideNote),
                          onTap: () {
                            Navigator.of(context).pop();
                            widget.onHideChrome!();
                          },
                        ),
                    ],
                  ),
                  Section(
                    children: [
                      RowTile(
                        chevron: false,
                        title: Text(l.settingsDeskPasswords),
                        subtitle: Text(
                          _count > 0
                              ? l.settingsDeskPasswordsCount(_count)
                              : l.settingsDeskPasswordsNone,
                        ),
                        trailing: TextButton(
                          onPressed: _count > 0 && !_forgetting
                              ? _forget
                              : null,
                          child: Text(
                            l.settingsDeskPasswordsForget,
                            style: TextStyle(
                              color: _count > 0 && !_forgetting
                                  ? c.danger
                                  : null,
                            ),
                          ),
                        ),
                      ),
                      if (_error case final error?)
                        Padding(
                          padding: const EdgeInsets.all(14),
                          child: Text(
                            friendlyError(error, l),
                            style: TextStyle(
                              fontSize: Fs.small,
                              color: c.danger,
                            ),
                          ),
                        ),
                    ],
                  ),
                ],
              );
            },
          ),
        ),
      );
  }
}
