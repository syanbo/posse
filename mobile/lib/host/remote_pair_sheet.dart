import 'dart:async';

import 'package:flutter/material.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/e2ee.dart';
import '../protocol/race.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'remote_pair.dart';

/// 展示通过主 Mac 一键接入（或原位刷新）SSH 远程机的底部面板。
/// 承载实时阶段进度、三态 SSH 认证交互（密码、主机指纹确认、安全密钥触摸）与可取消直连切换。
Future<bool?> showRemotePairSheet(
  BuildContext context, {
  required PosseAppModel model,
  required RemoteHostSummary host,
  SavedComputer? existingComputer,
  String? sourceHostKey,
}) {
  FocusManager.instance.primaryFocus?.unfocus();
  return showModalBottomSheet<bool>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    isDismissible: false,
    enableDrag: false,
    builder: (_) => RemotePairSheet(
      model: model,
      host: host,
      existingComputer: existingComputer,
      sourceHostKey: sourceHostKey ?? model.currentPublicKey,
    ),
  );
}

class RemotePairSheet extends StatefulWidget {
  const RemotePairSheet({
    super.key,
    required this.model,
    required this.host,
    this.existingComputer,
    this.sourceHostKey,
    this.controller,
  });

  final PosseAppModel model;
  final RemoteHostSummary host;
  final SavedComputer? existingComputer;
  final String? sourceHostKey;
  final RemotePairJobController? controller;

  @override
  State<RemotePairSheet> createState() => _RemotePairSheetState();
}

class _RemotePairSheetState extends State<RemotePairSheet> {
  late final RemotePairJobController _controller;
  late final bool _ownsController;
  final _secretController = TextEditingController();
  var _obscureSecret = true;
  String? _secretPromptId;
  var _seenClearSeq = 0;

  var _connectingDirect = false;
  CancelToken? _directCancel;
  Object? _directError;
  RemotePairResult? _pairedResult;

  @override
  void initState() {
    super.initState();
    _ownsController = widget.controller == null;
    _controller =
        widget.controller ??
        RemotePairJobController(
          model: widget.model,
          host: widget.host,
          expectedSourceHostKey: widget.sourceHostKey,
        );
    _controller.addListener(_onControllerChanged);
    _seenClearSeq = _controller.promptClearSeq;
    _secretPromptId = _controller.activePrompt?.kind == 'secret'
        ? _controller.activePrompt!.promptId
        : null;
    if (_controller.phase == RemotePairPhase.idle) {
      unawaited(_controller.start());
    } else if (_controller.phase == RemotePairPhase.paired &&
        _controller.result != null) {
      unawaited(_connectDirect(_controller.result!));
    }
  }

  @override
  void dispose() {
    _directCancel?.cancel();
    _directCancel = null;
    _controller.removeListener(_onControllerChanged);
    if (_ownsController) {
      _controller.dispose();
    }
    _secretController.clear();
    _secretController.dispose();
    super.dispose();
  }

  void _onControllerChanged() {
    if (!mounted) return;
    if (_seenClearSeq != _controller.promptClearSeq) {
      _seenClearSeq = _controller.promptClearSeq;
      _secretController.clear();
      _obscureSecret = true;
      _secretPromptId = null;
    }
    final prompt = _controller.activePrompt;
    if (prompt != null) {
      if (prompt.kind != 'secret') {
        if (_secretController.text.isNotEmpty) {
          _secretController.clear();
        }
        _secretPromptId = null;
      } else if (_secretPromptId != prompt.promptId) {
        _secretController.clear();
        _obscureSecret = true;
        _secretPromptId = prompt.promptId;
      }
    }

    if (_controller.phase == RemotePairPhase.paired &&
        _controller.result != null &&
        _pairedResult == null &&
        !_connectingDirect) {
      unawaited(_connectDirect(_controller.result!));
    }
    setState(() {});
  }

  Future<void> _connectDirect(RemotePairResult res) async {
    _pairedResult = res;
    _directError = null;
    _connectingDirect = true;
    _directCancel?.cancel();
    final cancel = CancelToken();
    _directCancel = cancel;
    if (mounted) setState(() {});

    // 核对已知公钥：既保护原位刷新，也校验主 Mac 清单已给出的远端公钥不被篡改。
    final existing = widget.existingComputer;
    if (existing != null &&
        existing.publicKeyB64.isNotEmpty &&
        res.remotePublicKey.isNotEmpty &&
        existing.publicKeyB64 != res.remotePublicKey) {
      if (!mounted || cancel.cancelled) return;
      setState(() {
        _connectingDirect = false;
        _directError = const RemoteKeyMismatchException();
      });
      return;
    }
    if (widget.host.remotePublicKey.isNotEmpty &&
        res.remotePublicKey.isNotEmpty &&
        widget.host.remotePublicKey != res.remotePublicKey) {
      if (!mounted || cancel.cancelled) return;
      setState(() {
        _connectingDirect = false;
        _directError = const RemoteKeyMismatchException();
      });
      return;
    }

    final ok = await widget.model.connectCode(
      res.pairCode,
      initialQuicUrls: res.quicUrls,
      existingComputerId: existing?.id,
      sourceHostKey: _controller.sourceHostKey.isNotEmpty
          ? _controller.sourceHostKey
          : widget.sourceHostKey,
      sourceRemoteId: widget.host.id,
      preferredName: widget.host.name.isNotEmpty
          ? widget.host.name
          : res.hostName,
      preferredPlatform: res.platform,
      preferredEdition: res.edition,
      preferredManaged: res.managed,
      preferredVersion: res.version,
      isNewRemotePair: existing == null,
      cancelToken: cancel,
    );
    if (!mounted || cancel.cancelled) return;
    if (ok) {
      Navigator.of(context).pop(true);
      return;
    }
    setState(() {
      _connectingDirect = false;
      _directError = widget.model.error ?? StateError('no reachable endpoint');
    });
  }

  Future<void> _submitSecret(RemotePairPrompt prompt) async {
    final answer = _secretController.text;
    final ok = await _controller.replyAuth(
      promptId: prompt.promptId,
      accepted: true,
      answer: answer,
    );
    // 仅在仍为同一提示时清理输入框，防止迟到回复误清后续新提示的内容。
    if (ok && mounted && _secretPromptId == prompt.promptId) {
      _secretController.clear();
    }
  }

  Future<void> _retry() async {
    final res = _pairedResult;
    // 若已拿到有效票据且并非身份/凭据/目标缺失错误，优先直接重连远端，无需再走一遍 SSH 认证。
    if (res != null &&
        _directError != null &&
        _directError is! RemoteKeyMismatchException &&
        _directError is! RemoteTargetMissingException &&
        _directError is! E2eeException &&
        _directError is! RpcException) {
      await _connectDirect(res);
      return;
    }
    _pairedResult = null;
    _directError = null;
    _connectingDirect = false;
    await _controller.start();
  }

  Future<void> _cancelAndClose() async {
    _directCancel?.cancel();
    _directCancel = null;
    await _controller.cancel();
    if (mounted) Navigator.of(context).pop(false);
  }

  String _stageText(AppLocalizations l) {
    if (_connectingDirect) return l.remotePairStageConnecting;
    if (_controller.phase == RemotePairPhase.reattaching) {
      return l.remotePairStageReattaching;
    }
    return switch (_controller.stage) {
      'probe' => l.remotePairStageProbe,
      'start' => l.remotePairStageStart,
      'handshake' => l.remotePairStageHandshake,
      'pairing' => l.remotePairStagePairing,
      _ => l.remotePairStageAuth,
    };
  }

  String _pairErrorText(AppLocalizations l) {
    if (_controller.errorMessage.isNotEmpty) {
      return _controller.errorMessage;
    }
    return switch (_controller.errorCode) {
      'connection_lost' => l.remotePairErrorConnectionLost,
      _ => l.errorCantConnect,
    };
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final bottomInset = MediaQuery.viewInsetsOf(context).bottom;
    final safeBottom = MediaQuery.paddingOf(context).bottom;
    final isRefresh = widget.existingComputer != null;
    final prompt = _controller.activePrompt;

    return Padding(
      padding: EdgeInsets.only(bottom: bottomInset),
      child: SingleChildScrollView(
        padding: EdgeInsets.fromLTRB(16, 8, 16, 16 + safeBottom),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              children: [
                ReiconView(Reicons.server, size: Ic.button, color: c.accent),
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        isRefresh
                            ? l.remotePairRefreshTitle
                            : l.remotePairTitle,
                        style: TextStyle(
                          fontSize: Fs.title,
                          fontWeight: Fw.bold,
                          color: c.text,
                        ),
                      ),
                      const SizedBox(height: 2),
                      Text(
                        '${widget.host.displayName} · ${widget.host.displayTarget}',
                        style: mono(Fs.small, color: c.muted),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                      ),
                    ],
                  ),
                ),
                // 始终可用的作业取消入口（即使应答在途、换线续订或直连中也能随时安全退出）。
                IconButton(
                  tooltip: l.remotePairCancel,
                  onPressed: _cancelAndClose,
                  icon: ReiconView(Reicons.close, size: Ic.button, color: c.muted),
                ),
              ],
            ),
            const SizedBox(height: 16),
            if (_directError != null)
              ..._buildDirectError(c, l)
            else if (_controller.phase == RemotePairPhase.failed)
              ..._buildJobError(c, l)
            else if (prompt != null && !_connectingDirect)
              ..._buildPrompt(c, l, prompt)
            else
              ..._buildProgress(c, l),
          ],
        ),
      ),
    );
  }

  List<Widget> _buildProgress(PosseColors c, AppLocalizations l) {
    return [
      Container(
        padding: const EdgeInsets.all(14),
        decoration: BoxDecoration(
          color: c.card,
          borderRadius: BorderRadius.circular(Rd.card),
          border: Border.all(color: c.line),
        ),
        child: Row(
          children: [
            const HexSpinner(size: Ic.medium),
            const SizedBox(width: 12),
            Expanded(
              child: Text(
                _stageText(l),
                style: TextStyle(
                  fontSize: Fs.body,
                  height: Lh.body,
                  color: c.text,
                ),
              ),
            ),
          ],
        ),
      ),
      const SizedBox(height: 16),
      OutlinedButton(
        onPressed: _cancelAndClose,
        child: Text(l.remotePairCancel),
      ),
    ];
  }

  List<Widget> _buildPrompt(
    PosseColors c,
    AppLocalizations l,
    RemotePairPrompt prompt,
  ) {
    final disabled =
        _controller.replying ||
        _controller.phase == RemotePairPhase.reattaching;
    if (prompt.kind == 'notify') {
      return [
        Container(
          padding: const EdgeInsets.all(14),
          decoration: BoxDecoration(
            color: c.soft(c.accent),
            borderRadius: BorderRadius.circular(Rd.card),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  ReiconView(Reicons.key, size: Ic.medium, color: c.accent),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      l.remotePairPromptNotifyTitle,
                      style: TextStyle(
                        fontSize: Fs.body,
                        fontWeight: Fw.medium,
                        color: c.text,
                      ),
                    ),
                  ),
                  const HexSpinner(size: Ic.small),
                ],
              ),
              const SizedBox(height: 8),
              Text(
                prompt.text,
                style: mono(Fs.small, color: c.text, height: Lh.code),
              ),
              const SizedBox(height: 6),
              Text(
                l.remotePairPromptNotifyHint,
                style: TextStyle(
                  fontSize: Fs.small,
                  height: Lh.body,
                  color: c.muted,
                ),
              ),
            ],
          ),
        ),
        const SizedBox(height: 16),
        OutlinedButton(
          onPressed: _cancelAndClose,
          child: Text(l.remotePairCancel),
        ),
      ];
    }

    if (prompt.kind == 'confirm') {
      return [
        Container(
          padding: const EdgeInsets.all(14),
          decoration: BoxDecoration(
            color: c.soft(c.honey),
            borderRadius: BorderRadius.circular(Rd.card),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  ReiconView(Reicons.warning, size: Ic.medium, color: c.honey),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      l.remotePairPromptConfirmTitle,
                      style: TextStyle(
                        fontSize: Fs.body,
                        fontWeight: Fw.medium,
                        color: c.text,
                      ),
                    ),
                  ),
                ],
              ),
              const SizedBox(height: 8),
              Text(
                prompt.text,
                style: mono(Fs.small, color: c.text, height: Lh.code),
              ),
            ],
          ),
        ),
        if (_controller.replyError != null) ...[
          const SizedBox(height: 12),
          NoticeBar(friendlyError(_controller.replyError!, l)),
        ],
        const SizedBox(height: 16),
        Row(
          children: [
            Expanded(
              child: OutlinedButton(
                onPressed: disabled
                    ? null
                    : () => _controller.replyAuth(
                        promptId: prompt.promptId,
                        accepted: false,
                      ),
                child: Text(l.remotePairReject),
              ),
            ),
            const SizedBox(width: 12),
            Expanded(
              child: FilledButton(
                autofocus: false,
                onPressed: disabled
                    ? null
                    : () => _controller.replyAuth(
                        promptId: prompt.promptId,
                        accepted: true,
                      ),
                child: Text(l.remotePairPromptConfirmTrust),
              ),
            ),
          ],
        ),
      ];
    }

    // secret（密码或密钥口令）
    return [
      Row(
        children: [
          ReiconView(Reicons.lock, size: Ic.medium, color: c.accent),
          const SizedBox(width: 8),
          Expanded(
            child: Text(
              l.remotePairPromptSecretTitle,
              style: TextStyle(
                fontSize: Fs.body,
                fontWeight: Fw.medium,
                color: c.text,
              ),
            ),
          ),
        ],
      ),
      const SizedBox(height: 8),
      Text(
        prompt.text,
        style: mono(Fs.small, color: c.muted, height: Lh.code),
      ),
      const SizedBox(height: 12),
      TextField(
        controller: _secretController,
        obscureText: _obscureSecret,
        autocorrect: false,
        enableSuggestions: false,
        enableIMEPersonalizedLearning: false,
        enabled: !disabled,
        textInputAction: TextInputAction.done,
        onSubmitted: (_) {
          if (!disabled) unawaited(_submitSecret(prompt));
        },
        decoration: InputDecoration(
          hintText: l.remotePairPromptSecretHint,
          suffixIcon: IconButton(
            onPressed: () => setState(() => _obscureSecret = !_obscureSecret),
            icon: ReiconView(
              _obscureSecret ? Reicons.eye : Reicons.eyeOff,
              size: Ic.medium,
              color: c.muted,
            ),
          ),
        ),
      ),
      if (_controller.replyError != null) ...[
        const SizedBox(height: 12),
        NoticeBar(friendlyError(_controller.replyError!, l)),
      ],
      const SizedBox(height: 16),
      Row(
        children: [
          Expanded(
            child: OutlinedButton(
              onPressed: disabled
                  ? null
                  : () => _controller.replyAuth(
                      promptId: prompt.promptId,
                      accepted: false,
                    ),
              child: Text(l.remotePairReject),
            ),
          ),
          const SizedBox(width: 12),
          Expanded(
            child: FilledButton(
              onPressed: disabled ? null : () => _submitSecret(prompt),
              child: Text(l.remotePairSubmit),
            ),
          ),
        ],
      ),
    ];
  }

  List<Widget> _buildJobError(PosseColors c, AppLocalizations l) {
    return [
      NoticeBar(_pairErrorText(l)),
      const SizedBox(height: 16),
      Row(
        children: [
          Expanded(
            child: OutlinedButton(
              onPressed: () => Navigator.of(context).pop(false),
              child: Text(l.remotePairClose),
            ),
          ),
          const SizedBox(width: 12),
          Expanded(
            child: FilledButton(
              onPressed: _retry,
              child: Text(l.remotePairRetry),
            ),
          ),
        ],
      ),
    ];
  }

  List<Widget> _buildDirectError(PosseColors c, AppLocalizations l) {
    final res = _pairedResult;
    final relayReady =
        res != null &&
        res.relayConfigured &&
        (res.relayState.isEmpty || res.relayState == 'ready');
    final noOffLan =
        res != null &&
        !relayReady &&
        res.tailscaleState != 'running' &&
        _directError is! RemoteKeyMismatchException &&
        _directError is! RemoteTargetMissingException;
    return [
      NoticeBar(friendlyError(_directError!, l)),
      if (res != null && res.relayError.isNotEmpty) ...[
        const SizedBox(height: 8),
        Text(
          res.relayError,
          style: TextStyle(fontSize: Fs.small, height: Lh.body, color: c.muted),
        ),
      ],
      if (noOffLan) ...[
        const SizedBox(height: 8),
        Text(
          l.remotePairNoOffLanHint,
          style: TextStyle(fontSize: Fs.small, height: Lh.body, color: c.muted),
        ),
      ],
      const SizedBox(height: 16),
      Row(
        children: [
          Expanded(
            child: OutlinedButton(
              onPressed: () => Navigator.of(context).pop(false),
              child: Text(l.remotePairClose),
            ),
          ),
          const SizedBox(width: 12),
          Expanded(
            child: FilledButton(
              onPressed: _retry,
              child: Text(l.remotePairRetry),
            ),
          ),
        ],
      ),
    ];
  }
}
