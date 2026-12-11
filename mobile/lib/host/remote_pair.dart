import 'dart:async';

import 'package:flutter/foundation.dart';

import '../app_state.dart';
import '../protocol/quic_socket.dart';
import '../protocol/rpc.dart';

/// 主 Mac 暴露给手机端的只读 SSH 远程机摘要。
class RemoteHostSummary {
  const RemoteHostSummary({
    required this.id,
    required this.name,
    required this.target,
    this.user = '',
    this.port = 0,
    this.icon = '',
    this.avatar = '',
    this.remotePublicKey = '',
  });

  final String id;
  final String name;
  final String target;
  final String user;
  final int port;
  final String icon;
  final String avatar;
  final String remotePublicKey;

  String get displayName => name.isNotEmpty ? name : target;

  String get displayTarget {
    var out = target;
    if (user.isNotEmpty && !out.contains('@')) {
      out = '$user@$out';
    }
    if (port > 0 && port != 22 && !out.endsWith(':$port')) {
      out = '$out:$port';
    }
    return out;
  }

  static RemoteHostSummary? fromJson(Object? raw) {
    if (raw is! Map) return null;
    final id = raw['id'];
    final target = raw['target'];
    if (id is! String || id.isEmpty || target is! String || target.isEmpty) {
      return null;
    }
    final portRaw = raw['port'];
    return RemoteHostSummary(
      id: id,
      name: raw['name'] as String? ?? '',
      target: target,
      user: raw['user'] as String? ?? '',
      port: portRaw is num ? portRaw.toInt() : 0,
      icon: raw['icon'] as String? ?? '',
      avatar: raw['avatar'] as String? ?? '',
      remotePublicKey: raw['remotePublicKey'] as String? ?? '',
    );
  }
}

/// 主 Mac 通过 askpass 转发到手机的 SSH 交互提示（口令、主机指纹确认、安全密钥触摸通知）。
class RemotePairPrompt {
  const RemotePairPrompt({
    required this.promptId,
    required this.kind,
    required this.text,
  });

  final String promptId;
  final String kind; // secret | confirm | notify
  final String text;
}

/// 远端主机签发并经主 Mac 透传的手机直连凭据与通道摘要。
class RemotePairResult {
  const RemotePairResult({
    required this.jobId,
    required this.hostId,
    required this.hostName,
    required this.remotePublicKey,
    required this.pairCode,
    required this.endpoint,
    required this.endpoints,
    required this.quicUrls,
    this.quicError = '',
    this.relayError = '',
    this.platform = '',
    this.arch = '',
    this.edition = '',
    this.managed = false,
    this.version = '',
    this.tailscaleState = '',
    this.tailscaleIp = '',
    this.relayConfigured = false,
    this.relayState = '',
  });

  final String jobId;
  final String hostId;
  final String hostName;
  final String remotePublicKey;
  final String pairCode;
  final String endpoint;
  final List<String> endpoints;
  final List<String> quicUrls;
  final String quicError;
  final String relayError;
  final String platform;
  final String arch;
  final String edition;
  final bool managed;
  final String version;
  final String tailscaleState;
  final String tailscaleIp;
  final bool relayConfigured;
  final String relayState;

  static RemotePairResult fromJson(Map<String, Object?> map) {
    final quicRaw = map['quic'];
    final quicUrls = quicRaw is Map
        ? quicUrlsOf(quicRaw.cast<String, Object?>())
        : const <String>[];
    final epsRaw = map['endpoints'];
    final endpoints = epsRaw is List
        ? epsRaw.whereType<String>().toList()
        : const <String>[];
    return RemotePairResult(
      jobId: map['jobId'] as String? ?? '',
      hostId: map['hostId'] as String? ?? '',
      hostName: map['hostName'] as String? ?? '',
      remotePublicKey: map['remotePublicKey'] as String? ?? '',
      pairCode: map['pairCode'] as String? ?? '',
      endpoint: map['endpoint'] as String? ?? '',
      endpoints: endpoints,
      quicUrls: quicUrls,
      quicError: map['quicError'] as String? ?? '',
      relayError: map['relayError'] as String? ?? '',
      platform: map['platform'] as String? ?? '',
      arch: map['arch'] as String? ?? '',
      edition: map['edition'] as String? ?? '',
      managed: map['managed'] == true,
      version: map['version'] as String? ?? '',
      tailscaleState: map['tailscaleState'] as String? ?? '',
      tailscaleIp: map['tailscaleIp'] as String? ?? '',
      relayConfigured: map['relayConfigured'] == true,
      relayState: map['relayState'] as String? ?? '',
    );
  }
}

enum RemotePairPhase { idle, running, reattaching, paired, failed, cancelled }

/// 托管单次通过主 Mac 接入远端 SSH 主机的流式配对作业：
/// 监听 [PosseAppModel] 连接变化，在 WS→QUIC 升级、中转打洞或瞬断重连时自动用同作业 ID 续订；
/// 换线期间保留旧流继续消费终态直到新流确认接管（收到 started/终态），避免唯一终态在交接窗口丢失。
class RemotePairJobController extends ChangeNotifier {
  RemotePairJobController({
    required this.model,
    required this.host,
    this.reattachTimeout = const Duration(seconds: 22),
    this.expectedSourceHostKey,
  });

  final PosseAppModel model;
  final RemoteHostSummary host;
  final Duration reattachTimeout;
  final String? expectedSourceHostKey;

  RemotePairPhase phase = RemotePairPhase.idle;
  String stage = 'auth';
  double progress = 0;
  String? jobId;
  String sourceHostKey = '';
  RemotePairPrompt? activePrompt;
  RemotePairResult? result;
  String errorCode = '';
  String errorMessage = '';
  bool replying = false;
  Object? replyError;
  // 每次提示被明确撤下、替换或作业重置/终止时递增，界面据此清空密码框；同一提示在换线续订期间不递增以保留已输入内容。
  int promptClearSeq = 0;

  PhoneRpc? _boundRpc;
  RpcStream? _stream;
  StreamSubscription<Map<String, Object?>>? _sub;
  // 换线平滑交接：在新流收到首帧确认接管前，保留旧流继续消费可能先到达的终态帧。
  RpcStream? _retiringStream;
  StreamSubscription<Map<String, Object?>>? _retiringSub;
  Timer? _reattachTimer;
  Timer? _firstFrameTimer;
  Timer? _reconcilePromptTimer;
  var _jobGen = 0;
  var _streamGen = 0;
  var _listening = false;
  var _terminalReceived = false;
  var _cancelled = false;
  var _disposed = false;

  Future<void> start() async {
    if (_disposed) return;
    _jobGen++;
    _cleanupStreams();
    _stopTimers();

    _terminalReceived = false;
    _cancelled = false;
    jobId = null;
    activePrompt = null;
    promptClearSeq++;
    result = null;
    errorCode = '';
    errorMessage = '';
    replyError = null;
    replying = false;
    stage = 'auth';
    progress = 0;

    final rpc = model.rpc;
    final hostKey = model.currentPublicKey ?? '';
    if (rpc == null ||
        hostKey.isEmpty ||
        (expectedSourceHostKey != null &&
            expectedSourceHostKey!.isNotEmpty &&
            hostKey != expectedSourceHostKey)) {
      phase = RemotePairPhase.failed;
      errorCode = 'connection_lost';
      notifyListeners();
      return;
    }

    sourceHostKey = hostKey;
    phase = RemotePairPhase.running;
    _ensureModelListener();
    notifyListeners();

    await _openStream(
      rpc,
      'posse.remote.pair',
      {'hostId': host.id},
      isAttach: false,
      keepRetiring: false,
    );
  }

  Future<bool> replyAuth({
    required String promptId,
    required bool accepted,
    String answer = '',
  }) async {
    if (_disposed ||
        _cancelled ||
        _terminalReceived ||
        replying ||
        phase != RemotePairPhase.running) {
      return false;
    }
    final curPrompt = activePrompt;
    if (curPrompt == null ||
        curPrompt.promptId != promptId ||
        curPrompt.kind == 'notify') {
      return false;
    }
    final id = jobId;
    final rpc = _currentSameHostRpc();
    if (id == null || rpc == null) {
      replyError = PhoneError(PhoneError.notConnected);
      notifyListeners();
      return false;
    }
    final reqJobGen = _jobGen;
    final reqJobId = id;
    replying = true;
    replyError = null;
    notifyListeners();
    try {
      await rpc.call('posse.remote.authReply', {
        'jobId': id,
        'promptId': promptId,
        'accepted': accepted,
        'answer': answer,
      });
      if (_disposed || reqJobGen != _jobGen || jobId != reqJobId) return false;
      if (activePrompt?.promptId == promptId) {
        activePrompt = null;
      }
      return true;
    } catch (error) {
      if (_disposed || reqJobGen != _jobGen || jobId != reqJobId) return false;
      if (error is RpcException && error.code == 'closed' && _canReattach()) {
        // 应答途中连接断开：等待续订快照确认提示是否仍活跃，避免盲目重复提交旧提示。
        _enterReattaching();
      } else {
        replyError = error;
      }
      return false;
    } finally {
      if (!_disposed && reqJobGen == _jobGen && jobId == reqJobId) {
        replying = false;
        notifyListeners();
      }
    }
  }

  Future<void> cancel() async {
    if (_cancelled || _terminalReceived) return;
    _cancelled = true;
    final id = jobId;
    final rpc = _currentSameHostRpc() ?? _boundRpc;
    _stopTimers();
    _detachModelListener();
    _cleanupStreams();
    activePrompt = null;
    promptClearSeq++;
    replying = false;
    phase = RemotePairPhase.cancelled;
    if (!_disposed) notifyListeners();
    _sendBestEffortCancel(rpc, id);
  }

  void _sendBestEffortCancel(PhoneRpc? rpc, String? id) {
    if (id == null || rpc == null) return;
    unawaited(
      rpc
          .call(
            'posse.remote.cancel',
            {'jobId': id},
            timeout: const Duration(seconds: 5),
          )
          .catchError((Object _) => <String, Object?>{}),
    );
  }

  PhoneRpc? _currentSameHostRpc() {
    if (model.disconnected) return null;
    if (sourceHostKey.isNotEmpty && model.currentPublicKey != sourceHostKey) {
      return null;
    }
    return model.rpc;
  }

  void _ensureModelListener() {
    if (_listening) return;
    _listening = true;
    model.addListener(_onModelChanged);
  }

  void _detachModelListener() {
    if (!_listening) return;
    _listening = false;
    model.removeListener(_onModelChanged);
  }

  void _onModelChanged() {
    if (_disposed || _cancelled || _terminalReceived) return;
    // 用户主动断开或切换到了另一台主 Mac：先尽力取消原作业再结束等待。
    if (model.disconnected ||
        (model.currentPublicKey != null &&
            model.currentPublicKey != sourceHostKey)) {
      _sendBestEffortCancel(_boundRpc, jobId);
      _fail('connection_lost', '');
      return;
    }
    final currentRpc = model.rpc;
    final id = jobId;
    if (currentRpc == null || id == null) return;
    if (!identical(currentRpc, _boundRpc)) {
      unawaited(
        _openStream(
          currentRpc,
          'posse.remote.attach',
          {'jobId': id},
          isAttach: true,
          keepRetiring: true,
        ),
      );
    }
  }

  Future<void> _openStream(
    PhoneRpc rpc,
    String method,
    Map<String, Object?> params, {
    required bool isAttach,
    required bool keepRetiring,
  }) async {
    final gen = ++_streamGen;
    final reqJobGen = _jobGen;
    if (keepRetiring && _stream != null) {
      _promoteCurrentToRetiring();
    } else {
      _cleanupActiveStream();
    }
    _boundRpc = rpc;
    if (isAttach) {
      phase = RemotePairPhase.reattaching;
      notifyListeners();
    }
    _armFirstFrameTimer(gen);
    try {
      final stream = await rpc.subscribe(method, params);
      if (_disposed ||
          _cancelled ||
          _terminalReceived ||
          reqJobGen != _jobGen ||
          gen != _streamGen) {
        unawaited(stream.cancel());
        return;
      }
      _stream = stream;
      var gotSnapshotStart = false;
      _sub = stream.frames.listen(
        (frame) {
          if (_disposed || reqJobGen != _jobGen || gen != _streamGen) return;
          if (!gotSnapshotStart) {
            gotSnapshotStart = true;
            _firstFrameTimer?.cancel();
            _firstFrameTimer = null;
            _reattachTimer?.cancel();
            _reattachTimer = null;
            _cleanupRetiringStream();
          }
          _handleFrame(frame, isAttach: isAttach);
        },
        onError: (Object error) {
          if (_disposed || reqJobGen != _jobGen || gen != _streamGen) return;
          _firstFrameTimer?.cancel();
          _firstFrameTimer = null;
          _handleStreamError(error);
        },
        onDone: () {
          if (_disposed || reqJobGen != _jobGen || gen != _streamGen) return;
          _firstFrameTimer?.cancel();
          _firstFrameTimer = null;
          _handleStreamClosed();
        },
      );
    } catch (error) {
      if (_disposed || reqJobGen != _jobGen || gen != _streamGen) return;
      _firstFrameTimer?.cancel();
      _firstFrameTimer = null;
      _handleStreamError(error);
    }
  }

  void _armFirstFrameTimer(int gen) {
    _firstFrameTimer?.cancel();
    _firstFrameTimer = Timer(reattachTimeout, () {
      if (_disposed || _cancelled || _terminalReceived || gen != _streamGen) {
        return;
      }
      _fail('connection_lost', '');
    });
  }

  void _promoteCurrentToRetiring() {
    _cleanupRetiringStream();
    final oldStream = _stream;
    final oldSub = _sub;
    _stream = null;
    _sub = null;
    if (oldStream == null || oldSub == null) return;
    _retiringStream = oldStream;
    _retiringSub = oldSub;
    // 旧流在新流确认接管前仅继续接收终态帧（paired / error），避免交接瞬间遗失唯一凭据。
    oldSub
      ..onData((frame) {
        if (_disposed || _cancelled || _terminalReceived) return;
        final type = frame['type'] as String? ?? '';
        if (type == 'paired' || type == 'error') {
          _handleFrame(frame, isAttach: false);
        }
      })
      ..onError((Object _) {
        if (identical(_retiringStream, oldStream)) {
          _cleanupRetiringStream();
        }
      })
      ..onDone(() {
        if (identical(_retiringStream, oldStream)) {
          _cleanupRetiringStream();
        }
      });
  }

  void _handleFrame(Map<String, Object?> frame, {required bool isAttach}) {
    final type = frame['type'] as String? ?? '';
    final fid = frame['jobId'] as String?;
    if (fid != null && fid.isNotEmpty) {
      jobId = fid;
    }
    switch (type) {
      case 'started':
        if (isAttach) {
          final snapPromptId = frame['promptId'] as String? ?? '';
          _reconcilePromptTimer?.cancel();
          _reconcilePromptTimer = null;
          if (snapPromptId.isNotEmpty &&
              activePrompt != null &&
              activePrompt!.promptId == snapPromptId) {
            // 服务端权威首帧确认同一提示仍活跃：保留界面提示与用户输入，不闪烁清屏。
            replyError = null;
          } else {
            // 权威快照无提示或指向其他提示：立刻隐藏旧提示阻止误操作；
            // 若未携带 promptId（兼容旧/模拟服务端），稍候 150ms 无同 promptId 回放再递增 promptClearSeq 清空密码缓冲。
            final hadPrompt = activePrompt != null;
            activePrompt = null;
            replyError = null;
            if (snapPromptId.isNotEmpty) {
              promptClearSeq++;
            } else if (hadPrompt) {
              final genAtStart = _jobGen;
              _reconcilePromptTimer = Timer(const Duration(milliseconds: 150), () {
                if (_disposed || genAtStart != _jobGen || activePrompt != null) {
                  return;
                }
                promptClearSeq++;
                notifyListeners();
              });
            }
          }
          if (phase == RemotePairPhase.reattaching) {
            phase = RemotePairPhase.running;
          }
        }
        notifyListeners();
        // 若换线发生在首帧 started 到达之前，拿到 jobId 后立刻迁到当前最新 RPC，不等下一次模型通知。
        final currentRpc = _currentSameHostRpc();
        if (jobId != null &&
            currentRpc != null &&
            !identical(currentRpc, _boundRpc)) {
          unawaited(
            _openStream(
              currentRpc,
              'posse.remote.attach',
              {'jobId': jobId!},
              isAttach: true,
              keepRetiring: true,
            ),
          );
        }
      case 'stage':
        final nextStage = frame['stage'] as String? ?? '';
        if (nextStage.isNotEmpty) stage = nextStage;
        final pct = frame['progress'];
        if (pct is num) progress = pct.toDouble();
        notifyListeners();
      case 'prompt':
        final pid = frame['promptId'] as String? ?? '';
        final kind = frame['kind'] as String? ?? 'secret';
        final text = frame['text'] as String? ?? '';
        if (pid.isNotEmpty) {
          _reconcilePromptTimer?.cancel();
          _reconcilePromptTimer = null;
          activePrompt = RemotePairPrompt(
            promptId: pid,
            kind: kind,
            text: text,
          );
          replyError = null;
          notifyListeners();
        }
      case 'promptDismiss':
        final pid = frame['promptId'] as String? ?? '';
        if (activePrompt != null &&
            (pid.isEmpty || activePrompt!.promptId == pid)) {
          _reconcilePromptTimer?.cancel();
          _reconcilePromptTimer = null;
          activePrompt = null;
          promptClearSeq++;
          notifyListeners();
        }
      case 'paired':
        if (_terminalReceived) return;
        _terminalReceived = true;
        activePrompt = null;
        promptClearSeq++;
        replying = false;
        result = RemotePairResult.fromJson(frame);
        phase = RemotePairPhase.paired;
        _stopTimers();
        _detachModelListener();
        _cleanupStreams();
        notifyListeners();
      case 'error':
        if (_terminalReceived) return;
        final code = frame['code'] as String? ?? 'failed';
        final message = frame['message'] as String? ?? '';
        _fail(code, message);
    }
  }

  void _handleStreamError(Object error) {
    if (_cancelled || _terminalReceived) return;
    if (error is RpcException) {
      if (error.code == 'closed' && _canReattach()) {
        _enterReattaching();
        return;
      }
      _fail(error.code, error.message);
      return;
    }
    if (_canReattach()) {
      _enterReattaching();
      return;
    }
    _fail('connection_lost', '');
  }

  void _handleStreamClosed() {
    if (_cancelled || _terminalReceived) return;
    if (_canReattach()) {
      _enterReattaching();
      return;
    }
    _fail('connection_lost', '');
  }

  bool _canReattach() =>
      jobId != null &&
      !model.disconnected &&
      (model.currentPublicKey == null ||
          model.currentPublicKey == sourceHostKey);

  void _enterReattaching() {
    _cleanupActiveStream();
    final nextRpc = _currentSameHostRpc();
    if (nextRpc != null && !identical(nextRpc, _boundRpc) && jobId != null) {
      phase = RemotePairPhase.reattaching;
      notifyListeners();
      unawaited(
        _openStream(
          nextRpc,
          'posse.remote.attach',
          {'jobId': jobId!},
          isAttach: true,
          keepRetiring: false,
        ),
      );
      return;
    }
    _boundRpc = null;
    phase = RemotePairPhase.reattaching;
    _reattachTimer ??= Timer(reattachTimeout, () {
      if (_disposed || _cancelled || _terminalReceived) return;
      _fail('connection_lost', '');
    });
    notifyListeners();
  }

  void _fail(String code, String message) {
    if (_terminalReceived) return;
    _terminalReceived = true;
    activePrompt = null;
    promptClearSeq++;
    replying = false;
    errorCode = code;
    errorMessage = message;
    phase = RemotePairPhase.failed;
    _stopTimers();
    _detachModelListener();
    _cleanupStreams();
    if (!_disposed) notifyListeners();
  }

  void _stopTimers() {
    _reattachTimer?.cancel();
    _reattachTimer = null;
    _firstFrameTimer?.cancel();
    _firstFrameTimer = null;
    _reconcilePromptTimer?.cancel();
    _reconcilePromptTimer = null;
  }

  void _cleanupActiveStream() {
    unawaited(_sub?.cancel());
    _sub = null;
    unawaited(_stream?.cancel());
    _stream = null;
  }

  void _cleanupRetiringStream() {
    unawaited(_retiringSub?.cancel());
    _retiringSub = null;
    unawaited(_retiringStream?.cancel());
    _retiringStream = null;
  }

  void _cleanupStreams() {
    _streamGen++;
    _cleanupActiveStream();
    _cleanupRetiringStream();
  }

  @override
  void dispose() {
    if (!_terminalReceived && !_cancelled) {
      unawaited(cancel());
    } else {
      _stopTimers();
      _detachModelListener();
      _cleanupStreams();
    }
    _disposed = true;
    super.dispose();
  }
}
