import 'dart:async';
import 'dart:typed_data';

import 'package:posse_quic/posse_quic.dart' show TailscaleUdpBridge;

import '../protocol/rpc.dart';
import 'direct.dart';
import 'displays.dart';
import 'events.dart';
import 'keys.dart';
import 'plugin.dart';
import 'wire.dart';

/// [DeskPage] 与 [DeskPipController] 共用的桌面流退出串行栅栏：
/// 原生解码器（`posse/desk`）与单连接 `desk` 订阅均为单例，新的启动必须等待上一轮退订与停播完成，
/// 防止延迟执行的 `desk.unsubscribe` / `receiver.stop` 误杀刚开启的新流。
class DeskWatchBarrier {
  Future<void>? _tail;

  /// 返回当前在途清理任务（供调用方等待）。
  Future<void> waitPrevious() => _tail ?? Future<void>.value();

  /// 注册一个新的清理收尾 Future，返回它在队列中排在前面要等待的旧任务。
  /// 直接保存原始 [closing] 而不附加 wrapper Future，确保跨 Zone/测试收尾时立即可见。
  Future<void> register(Future<void> closing) {
    final prev = _tail ?? Future<void>.value();
    _tail = closing;
    return prev;
  }

  void clear(Future<void> closing) {
    if (identical(_tail, closing)) _tail = null;
  }
}

final deskWatchBarrier = DeskWatchBarrier();

/// 全屏 [DeskPage] 与全局 2D PiP 小窗之间的零重连流交接载荷。
/// 交接后原持有方不得再调用 `desk.unsubscribe` 或 `receiver.stop`，由接收方接管生命周期。
class DeskLiveHandoff {
  DeskLiveHandoff({
    required this.rpc,
    required this.deskSub,
    required this.deskFrames,
    this.deskEnded,
    required this.receiver,
    required this.textureId,
    required this.keys,
    required this.displays,
    required this.stats,
    required this.nack,
    required this.passwordEvent,
    required this.fpsChoice,
    required this.fps120,
    required this.resolutionChoice,
    required this.shieldSupported,
    required this.shielded,
    required this.virtualDisplaySupported,
    required this.moveActiveWindowSupported,
    required this.virtualActive,
    this.macLocked = false,
    this.noAccess = false,
    this.cursor,
    this.inputState,
    this.tsBridge,
    this.tsBridgeTarget,
    this.tsBridgeSessionGen = -1,
    this.relay,
    this.relayToken,
    this.readyPort,
    this.lanHost,
    this.lastReadyFrame,
    this.pauseSupported = false,
    this.resumeToken,
    this.pauseGraceSec = 60,
    this.detachGraceSec = 20,
    this.hasFrame = false,
    this.linkAlive = false,
    this.openedComputerKey,
  });

  final PhoneRpc rpc;
  final RpcStream deskSub;

  /// 已建立监听的单订阅流句柄；接收方通过 `onData`/`onError`/`onDone` 热切换回调，避免重复 listen。
  final StreamSubscription<Map<String, Object?>> deskFrames;

  /// 收到 `end` 帧或流关闭时完成的信号，供未消费兜底释放时等待 Mac 侧清理完毕。
  final Future<void>? deskEnded;
  final DeskReceiver receiver;
  final int textureId;
  final DeskTrafficKeys keys;
  final DeskDisplays displays;
  final DeskStats stats;
  final bool nack;
  final bool passwordEvent;
  final bool fpsChoice;
  final bool fps120;
  final bool resolutionChoice;
  final bool shieldSupported;
  final bool shielded;
  final bool virtualDisplaySupported;
  final bool moveActiveWindowSupported;
  final bool virtualActive;
  final bool macLocked;
  final bool noAccess;
  final DeskPoint? cursor;
  final DeskInputLinkState? inputState;
  final TailscaleUdpBridge? tsBridge;
  final DeskTailscaleTarget? tsBridgeTarget;
  final int tsBridgeSessionGen;
  final String? relay;
  final Uint8List? relayToken;
  final int? readyPort;
  final String? lanHost;
  final Map<String, Object?>? lastReadyFrame;
  final bool pauseSupported;
  final String? resumeToken;
  final int pauseGraceSec;
  final int detachGraceSec;
  final bool hasFrame;
  final bool linkAlive;
  final String? openedComputerKey;

  bool _consumed = false;
  bool get consumed => _consumed;

  /// 标记已被目标页面接管；防止被重复消费或误清理。
  bool consume() {
    if (_consumed) return false;
    _consumed = true;
    return true;
  }

  /// 若交接无人接管（例如路由未挂载或中途取消），兜底释放资源避免泄漏采集子进程与虚拟屏。
  Future<void> disposeIfUnused() async {
    if (_consumed) return;
    _consumed = true;
    final done = Completer<void>();
    final prev = deskWatchBarrier.register(done.future);
    try {
      await prev.catchError((Object _) {});
      final ended = Completer<void>();
      void signalEnd() {
        if (!ended.isCompleted) ended.complete();
      }

      if (deskEnded != null) {
        unawaited(
          deskEnded!.then((_) => signalEnd(), onError: (_) => signalEnd()),
        );
      }
      deskFrames.onData((frame) {
        if (frame['type'] == 'end') signalEnd();
      });
      deskFrames.onError((Object _) => signalEnd());
      deskFrames.onDone(signalEnd);
      try {
        await rpc.call(
          'desk.unsubscribe',
          const {},
          timeout: const Duration(seconds: 2),
        );
        await ended.future.timeout(const Duration(seconds: 2));
      } on Object {
        // 连接已断开或对端超时时忽略
      }
      await deskFrames.cancel();
      await deskSub.cancel();
      try {
        await receiver.stop();
      } on Object {
        // 忽略停止异常
      }
      tsBridge?.close();
    } finally {
      deskWatchBarrier.clear(done.future);
      if (!done.isCompleted) done.complete();
    }
  }
}
