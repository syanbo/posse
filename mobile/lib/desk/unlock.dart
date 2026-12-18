import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../l10n/l10n.dart';
import '../ui/theme.dart';
import 'wire.dart';

/// 勾了记住、发出去的密码在 Mac 报解锁时存不存：15 秒内解开的才存（输错的不记）；
/// [waitTyped] 是 Mac 还没报整串打完，这时解锁的不是这串密码（比如本机 Touch ID），不存。
bool deskSaveOnUnlock({
  required DateTime sentAt,
  required DateTime now,
  required bool waitTyped,
}) => !waitTyped && now.difference(sentAt) <= const Duration(seconds: 15);

/// 一次解锁发出去之后的等待：这段时间里不再发密码。连点「解锁」时后几遍会在 Mac 验证
/// 前一遍的工夫打进锁屏密码框，多算几次输错。Mac 报解锁就提前结束。
class DeskUnlockGate {
  static const wait = Duration(seconds: 3);

  DateTime? _sentAt;

  bool busy(DateTime now) => _sentAt != null && now.difference(_sentAt!) < wait;

  void sent(DateTime now) => _sentAt = now;

  void clear() => _sentAt = null;
}

/// 弹层的结果：[password] 为空是点了「忘掉密码」。
typedef MacPasswordAnswer = ({String? password, bool remember});

/// 问 Mac 的登录密码，用来在锁屏界面上解锁。[canRemember] 为假时不给「记住密码」，
/// [saved] 是这台电脑已经记着密码。取消为 null。
Future<MacPasswordAnswer?> askMacPassword(
  BuildContext context, {
  bool canRemember = true,
  bool saved = false,
}) {
  return showModalBottomSheet<MacPasswordAnswer>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    builder: (sheet) => _PasswordSheet(canRemember: canRemember, saved: saved),
  );
}

class _PasswordSheet extends StatefulWidget {
  const _PasswordSheet({required this.canRemember, required this.saved});

  final bool canRemember;
  final bool saved;

  @override
  State<_PasswordSheet> createState() => _PasswordSheetState();
}

class _PasswordSheetState extends State<_PasswordSheet> {
  final _password = TextEditingController();
  late var _remember = widget.saved;

  @override
  void initState() {
    super.initState();
    _password.addListener(() => setState(() {}));
  }

  @override
  void dispose() {
    _password.dispose();
    super.dispose();
  }

  void _submit() {
    if (_password.text.isEmpty) return;
    Navigator.of(context).pop((
      password: _password.text,
      remember: widget.canRemember && _remember,
    ));
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final keyboard = MediaQuery.viewInsetsOf(context).bottom;
    final safeBottom = keyboard > 0 ? 0.0 : MediaQuery.paddingOf(context).bottom;
    // 横屏时键盘占掉大半屏：「记住」和「解锁」跟输入框放一行，看得见输入框就点得到
    return Padding(
      padding: EdgeInsets.only(bottom: keyboard),
      child: SingleChildScrollView(
        padding: EdgeInsets.fromLTRB(16, 0, 16, 12 + safeBottom),
        child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              if (widget.canRemember || widget.saved)
                Row(
                  children: [
                    if (widget.canRemember)
                      Expanded(
                        child: Padding(
                          padding: const EdgeInsets.symmetric(
                            horizontal: 4,
                            vertical: 8,
                          ),
                          child: Text(
                            l.deskUnlockNoteRemember,
                            style: TextStyle(fontSize: Fs.small, color: c.muted),
                          ),
                        ),
                      )
                    else
                      const Spacer(),
                    if (widget.saved)
                      TextButton(
                        key: const Key('desk-password-forget'),
                        onPressed: () =>
                            Navigator.of(context)
                                .pop((password: null, remember: false)),
                        child: Text(
                          l.deskForgetPassword,
                          style: TextStyle(color: c.danger),
                        ),
                      ),
                  ],
                ),
              const SizedBox(height: 8),
              Row(
                children: [
                  Expanded(
                    child: TextField(
                      key: const Key('desk-password'),
                      controller: _password,
                      autofocus: true,
                      obscureText: true,
                      // 一条密码事件装得下的长度，Mac 的登录密码远到不了
                      inputFormatters: [
                        LengthLimitingTextInputFormatter(deskPasswordMaxChars),
                      ],
                      autocorrect: false,
                      enableSuggestions: false,
                      keyboardType: TextInputType.visiblePassword,
                      textInputAction: TextInputAction.done,
                      onSubmitted: (_) => _submit(),
                      decoration: InputDecoration(
                        hintText: l.deskPasswordHint,
                        fillColor: c.card,
                      ),
                    ),
                  ),
                  if (widget.canRemember) ...[
                    const SizedBox(width: 8),
                    FilterChip(
                      key: const Key('desk-password-remember'),
                      label: Text(l.deskRemember),
                      selected: _remember,
                      onSelected: (on) => setState(() => _remember = on),
                    ),
                  ],
                  const SizedBox(width: 8),
                  FilledButton(
                    key: const Key('desk-unlock-send'),
                    onPressed: _password.text.isEmpty ? null : _submit,
                    child: Text(l.deskUnlock),
                  ),
                ],
              ),
            ],
          ),
        ),
      );
  }
}

/// 记住的 Mac 登录密码，iOS 存在钥匙串里（DeskPassword.swift），安卓用 Keystore 的密钥加密后存在不进备份的目录（DeskPlugin.kt），按电脑的主机公钥分开。
class DeskPasswordStore {
  const DeskPasswordStore([
    this._channel = const MethodChannel('posse/desk/password'),
  ]);

  final MethodChannel _channel;

  /// 有没有记着。
  Future<bool> has(String key) async {
    try {
      return await _channel.invokeMethod<bool>('has', {'key': key}) ?? false;
    } on Object {
      return false;
    }
  }

  /// 没有时为 null。
  Future<String?> read(String key) async {
    try {
      return await _channel.invokeMethod<String>('read', {'key': key});
    } on Object {
      return null;
    }
  }

  Future<bool> save(String key, String password) async {
    try {
      return await _channel.invokeMethod<bool>('save', {
            'key': key,
            'password': password,
          }) ??
          false;
    } on Object {
      return false;
    }
  }

  /// 记着几台电脑的密码。
  Future<int> count() async {
    try {
      return await _channel.invokeMethod<int>('count') ?? 0;
    } on Object {
      return 0;
    }
  }

  Future<void> forgetAll() async {
    try {
      await _channel.invokeMethod<void>('forgetAll');
    } on Object {
      // 没有原生层就是没记着。
    }
  }

  Future<void> forget(String key) async {
    try {
      await _channel.invokeMethod<void>('forget', {'key': key});
    } on Object {
      // 没有原生层（测试）就是没记着。
    }
  }
}
