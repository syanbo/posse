import 'dart:async';

import 'rpc.dart';

/// 和电脑之间的往返延迟与活性监测：
///
/// 1. 延迟读数：若底层传输提供平滑 RTT（QUIC 的 `SmoothedRTT`，[PhoneRpc.transportRtt]），
///    前台每 [transportPollInterval] 直接读取本地内存值（零网络发包，不受同连接大块数据排队影响）；
///    否则回退为每 [interval] 发一次 `runtime.ping`（旧电脑无该方法时降级 `status.get`），
///    过滤期间收发超过 [_crowded] 的拥堵样本，取最近 3 次中位数；陈旧样本超 [sampleMaxAge] 且持续拥堵时清理。
///
/// 2. 断线检测：切网络、手机休眠后连接可能半开着，系统迟迟不报错。无论走 QUIC 还是 WebSocket，
///    应用层仍定期探活（前台 [interval]、后台 [backgroundInterval]）。首次超时 [timeout]、
///    补测超时 [retryTimeout]，连续 [misses] 次超时且期间没有收到任何请求的回复（推送不算），
///    就 [PhoneRpc.drop] 交给重连。交互请求卡顿超过阈值时可经 [nudge] 提前发起一次探活。
class LatencyMeter {
  LatencyMeter(
    this.rpc, {
    required this.onChange,
    this.interval = const Duration(seconds: 5),
    this.backgroundInterval = const Duration(seconds: 8),
    this.timeout = const Duration(seconds: 3),
    Duration? retryTimeout,
    this.misses = 3,
    this.transportPollInterval = const Duration(seconds: 1),
    this.sampleMaxAge = const Duration(seconds: 30),
    this.maxProgressGrace = const Duration(seconds: 30),
    DateTime Function()? now,
  }) : retryTimeout =
           retryTimeout ??
           (timeout < const Duration(seconds: 2)
               ? timeout
               : const Duration(seconds: 2)),
       _now = now ?? DateTime.now;

  final PhoneRpc rpc;

  /// 显示的读数（[latency]、[unresponsive]）变了时调用。
  final void Function() onChange;
  final Duration interval;
  final Duration backgroundInterval;
  final Duration timeout;
  final Duration retryTimeout;
  final int misses;
  final Duration transportPollInterval;
  final Duration sampleMaxAge;
  final Duration maxProgressGrace;
  final DateTime Function() _now;

  static const _crowded = 64 << 10;
  static const _nudgeCooldown = Duration(seconds: 2);

  final _samples = <Duration>[];
  Duration? _transportRtt;
  DateTime? _lastSampleAt;
  DateTime? _lastNudgeAt;
  DateTime? _progressGraceSince;
  DateTime? _lastProgressGraceAt;
  int _progressGraceReqSeq = 0;
  var _missed = 0;
  var _method = 'runtime.ping';
  var _inFlight = false;
  var _stopped = false;
  var _started = false;
  var _foreground = true;

  /// 为 true 时（如 PosseLink.wake 正在先建后断竞速），暂停本测量器的 drop 权限以免提前把 rpc 置空。
  var suppressDrop = false;
  Timer? _timer;
  Timer? _transportTimer;

  /// 当前对外展示的延迟读数：优先底层传输平滑 RTT，其次最近 3 次有效 ping 中位数；还没测到为空。
  Duration? get latency {
    if (_transportRtt != null) return _transportRtt;
    if (_samples.isEmpty) return null;
    final sorted = [..._samples]..sort();
    return sorted[sorted.length ~/ 2];
  }

  /// 最近一次 ping 超时、期间也没收到任何请求的回复（推送不算）。
  bool get unresponsive => _missed > 0;

  (int?, bool) _snapshot() => (latency?.inMilliseconds, unresponsive);

  void start() {
    if (_stopped || _started) return;
    _started = true;
    _transportRtt = _readTransportRtt();
    if (_snapshot().$1 != null) onChange();
    unawaited(tick());
    _rescheduleTimers();
  }

  void stop() {
    _stopped = true;
    _timer?.cancel();
    _timer = null;
    _transportTimer?.cancel();
    _transportTimer = null;
  }

  /// 切换前后台节拍：后台停止高频传输层 RTT 刷新并拉长 ping 探活间隔，降低蜂窝基带唤醒。
  void setForeground(bool foreground) {
    if (_stopped || _foreground == foreground) return;
    _foreground = foreground;
    if (!_started) return;
    if (_foreground) _refreshTransportRtt();
    _rescheduleTimers();
  }

  /// 线路发生漫游切换（如 Tailscale DERP ↔ Direct）时清空旧 ping 样本并立刻重测。
  void resetSamples() {
    if (_stopped) return;
    final before = _snapshot();
    _samples.clear();
    _lastSampleAt = null;
    _transportRtt = _readTransportRtt();
    if (_snapshot() != before) onChange();
    if (_started && !_inFlight) unawaited(tick());
  }

  /// 交互请求出现滞后时提前发起一次探活（带冷却防抖），不等下一轮定时器。
  void nudge() {
    if (_stopped || !_started || _inFlight) return;
    final t = _now();
    if (_lastNudgeAt != null && t.difference(_lastNudgeAt!) < _nudgeCooldown) {
      return;
    }
    _lastNudgeAt = t;
    unawaited(tick());
  }

  Duration? _readTransportRtt() {
    try {
      return rpc.transportRtt;
    } catch (_) {
      return null;
    }
  }

  void _refreshTransportRtt({bool notify = true}) {
    if (_stopped || _missed > 0) return;
    final before = _snapshot();
    final next = _readTransportRtt();
    if (next != null) {
      _transportRtt = next;
      _ensureTransportTimer();
    }
    if (notify && _snapshot() != before) onChange();
  }

  void _rescheduleTimers() {
    _timer?.cancel();
    _timer = null;
    _transportTimer?.cancel();
    _transportTimer = null;
    if (_stopped || !_started) return;
    final period = _foreground ? interval : backgroundInterval;
    _timer = Timer.periodic(period, (_) => unawaited(tick()));
    _ensureTransportTimer();
  }

  void _ensureTransportTimer() {
    if (_stopped ||
        !_started ||
        !_foreground ||
        _transportRtt == null ||
        _transportTimer != null ||
        transportPollInterval <= Duration.zero) {
      return;
    }
    _transportTimer = Timer.periodic(
      transportPollInterval,
      (_) => _refreshTransportRtt(),
    );
  }

  int _readDataProgress() {
    try {
      return rpc.dataProgress;
    } catch (_) {
      return 0;
    }
  }

  int _readCurrentRequestSeq() {
    try {
      return rpc.currentRequestSeq;
    } catch (_) {
      return 0;
    }
  }

  int _readLastCompletedRequestSeq() {
    try {
      return rpc.lastCompletedRequestSeq;
    } catch (_) {
      return 0;
    }
  }

  void _clearProgressGrace() {
    _progressGraceSince = null;
    _lastProgressGraceAt = null;
    _progressGraceReqSeq = 0;
  }

  /// 判断分片活跃宽限是否仍有效：仅当进入宽限期后新发出的 RPC 成功往返时清零宽限计时，
  /// 防止上行半开连接期间早先排队的旧响应或持续流推送无限续命；若距上次宽限检查跨越了长后台休眠则重新起算。
  bool _withinProgressGrace() {
    final now = _now();
    final sleepGap = maxProgressGrace > backgroundInterval
        ? maxProgressGrace * 2
        : backgroundInterval * 2;
    if (_lastProgressGraceAt != null &&
        now.difference(_lastProgressGraceAt!) > sleepGap) {
      _clearProgressGrace();
    }
    if (_progressGraceSince != null &&
        _readLastCompletedRequestSeq() >= _progressGraceReqSeq &&
        _progressGraceReqSeq > 0) {
      _clearProgressGrace();
    }
    _lastProgressGraceAt = now;
    _progressGraceSince ??= now;
    if (_progressGraceReqSeq == 0) {
      _progressGraceReqSeq = _readCurrentRequestSeq();
    }
    return now.difference(_progressGraceSince!) < maxProgressGrace;
  }

  /// 马上问一次电脑在不在，[within] 内有回话（这次的、别的请求的或宽限内的新分片）就算在。不计入延迟读数。
  Future<bool> probe(Duration within) async {
    final replies = rpc.repliesReceived;
    final progress = _readDataProgress();
    try {
      await rpc.call(_method, const {}, timeout: within);
      _clearProgressGrace();
      return true;
    } on RpcException catch (e) {
      return e.code != 'closed';
    } on TimeoutException {
      if (rpc.repliesReceived != replies) return true;
      return _readDataProgress() != progress && _withinProgressGrace();
    } catch (_) {
      return false;
    }
  }

  /// 测一次。上一次还没回来就跳过，不在慢线路上越堆越多。
  Future<void> tick() async {
    if (_inFlight || _stopped) return;
    _inFlight = true;
    final before = _snapshot();
    final rx = rpc.receivedBytes, tx = rpc.sentBytes;
    final replies = rpc.repliesReceived;
    final progress = _readDataProgress();
    final reqSeqAtStart = _readCurrentRequestSeq();
    final limit = _missed > 0 ? retryTimeout : timeout;
    final watch = Stopwatch()..start();
    var timedOut = false;
    try {
      await rpc.call(_method, const {}, timeout: limit);
      watch.stop();
      _missed = 0;
      _clearProgressGrace();
      final tr = _readTransportRtt();
      if (tr != null) {
        _transportRtt = tr;
        _ensureTransportTimer();
      }
      final moved = rpc.receivedBytes - rx + rpc.sentBytes - tx;
      if (moved <= _crowded) {
        _samples.add(watch.elapsed);
        if (_samples.length > 3) _samples.removeAt(0);
        _lastSampleAt = _now();
      } else if (_transportRtt == null &&
          _samples.isNotEmpty &&
          _lastSampleAt != null &&
          _now().difference(_lastSampleAt!) >= sampleMaxAge) {
        // 纯应用层测速长期被大流量过滤时清掉过时读数，避免一直展示旧延迟
        _samples.clear();
        _lastSampleAt = null;
      }
    } on RpcException catch (e) {
      if (e.missingMethod) {
        _method = 'status.get';
      }
      // closed：连接已经断了，重连那边会处理
    } on TimeoutException {
      timedOut = true;
      final hasReply = rpc.repliesReceived != replies;
      final hasProgress = _readDataProgress() != progress;
      if (hasReply &&
          _readLastCompletedRequestSeq() > reqSeqAtStart &&
          reqSeqAtStart > 0) {
        // 本轮探活发起之后新发出的 RPC 完成了往返，确认双向畅通
        _missed = 0;
        _clearProgressGrace();
      } else if (hasReply) {
        // 兼容期间收到其他请求回复的场景（含测试桩未推进 reqSeq）
        _missed = 0;
      } else if (hasProgress && _withinProgressGrace()) {
        // 经 AEAD 验签的合法下行分片持续到达且在 30s 宽限内，保持响应态不闪红也不触发 2s 补测
        _missed = 0;
      } else {
        _missed++;
      }
    } catch (_) {
      // 连接关掉后再发会抛错，下一轮这个测量器也停了
    } finally {
      _inFlight = false;
    }
    if (_stopped) return;
    if (_missed >= misses) {
      if (suppressDrop) {
        if (_snapshot() != before) onChange();
        return;
      }
      stop();
      rpc.drop();
    }
    if (_snapshot() != before) onChange();
    // 超时那一刻定时器多半也刚到，当时这一次还算在路上被跳过，要再等一整个间隔：
    // 没响应时马上补测，3 次超时大约 timeout + 2×retryTimeout 就能断开重连。
    // 只在等满了超时后补测：连接已经断了时发送立即失败，接着补测就成了只走微任务的死循环，
    // 断线通知在事件队列里永远轮不到，界面卡死
    if (timedOut && _missed > 0 && !_stopped) unawaited(tick());
  }
}
