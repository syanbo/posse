import 'dart:async';

import 'plugin.dart';

/// 远程桌面会话运行阶段（全屏与小窗共用统一状态机语义）。
enum DeskSessionPhase {
  idle,
  connecting,
  live,
  paused,
  resuming,
  failed,
}

/// 从 `ready` 帧解析的暂停与跨连接续接能力元数据。
class DeskResumeMeta {
  const DeskResumeMeta({
    required this.pauseSupported,
    this.token,
    this.graceSec = 60,
    this.detachGraceSec = 20,
    this.resumed = false,
  });

  final bool pauseSupported;
  final String? token;
  final int graceSec;
  final int detachGraceSec;
  final bool resumed;

  static DeskResumeMeta parse(Map<String, Object?> frame) {
    final pauseSupported = frame['pause'] == true;
    final resumed = frame['resumed'] == true;
    String? token;
    var graceSec = 60;
    var detachGraceSec = 20;
    final raw = frame['resume'];
    if (raw is Map) {
      final t = raw['token'];
      if (t is String && t.isNotEmpty) token = t;
      final g = raw['graceSec'];
      if (g is num && g > 0) graceSec = g.toInt();
      final dg = raw['detachGraceSec'];
      if (dg is num && dg > 0) detachGraceSec = dg.toInt();
    }
    return DeskResumeMeta(
      pauseSupported: pauseSupported,
      token: token,
      graceSec: graceSec,
      detachGraceSec: detachGraceSec,
      resumed: resumed,
    );
  }
}

/// 远程桌面热暂停/热恢复的统一状态持有器：
/// 由全屏 [DeskPage] 与全局小窗 [DeskPipController] 共享并在 [DeskLiveHandoff] 间无损交接，
/// 统一管理 `hasFrame` / `linkAlive` 门控、55s 本地兜底定时器与慢恢复提示延迟。
class DeskWarmState {
  static const defaultResumingSlowDelay = Duration(milliseconds: 800);
  static const defaultLinkAliveRetargetDelay = Duration(milliseconds: 1500);

  DeskSessionPhase phase = DeskSessionPhase.idle;
  bool pauseSupported = false;
  String? resumeToken;
  int pauseGraceSec = 60;
  int detachGraceSec = 20;
  bool hasFrame = false;
  bool linkAlive = false;
  bool resumingSlow = false;
  String? openedComputerKey;

  int _pauseEpoch = 0;
  Timer? _fallbackTimer;
  Timer? _resumingSlowTimer;
  Timer? _linkAliveTimer;

  /// 测试可覆写，避免单测等待真实 55s / 800ms / 1500ms。
  Duration? fallbackGraceOverride;
  Duration resumingSlowDelay = defaultResumingSlowDelay;
  Duration linkAliveRetargetDelay = defaultLinkAliveRetargetDelay;

  int get pauseEpoch => _pauseEpoch;

  /// 仅当服务端支持 `desk.pause` 且会话处于活跃/恢复态时走热暂停（否则回退旧主机退订路径）。
  bool get canWarmPause =>
      pauseSupported &&
      (phase == DeskSessionPhase.live || phase == DeskSessionPhase.resuming);

  /// 仅在稳定 `live` 态允许全屏 ↔ 小窗零重连接管，避免恢复中或暂停态发生半迁移。
  bool get canHandoff => phase == DeskSessionPhase.live;

  /// 是否有可安全显示的冻结末帧（暂停或恢复期间保留纹理不闪黑屏）。
  bool get showingFrozenFrame =>
      hasFrame &&
      (phase == DeskSessionPhase.paused ||
          phase == DeskSessionPhase.resuming ||
          phase == DeskSessionPhase.connecting);

  Duration get fallbackDuration {
    if (fallbackGraceOverride case final d?) return d;
    final secs = (pauseGraceSec - 5).clamp(5, 55);
    return Duration(seconds: secs);
  }

  void applyReadyFrame(Map<String, Object?> frame, {String? computerKey}) {
    final meta = DeskResumeMeta.parse(frame);
    pauseSupported = meta.pauseSupported;
    resumeToken = meta.token;
    pauseGraceSec = meta.graceSec;
    detachGraceSec = meta.detachGraceSec;
    if (computerKey != null) openedComputerKey = computerKey;
  }

  void enterConnecting({bool keepFrozenFrame = false}) {
    cancelTimers();
    phase = DeskSessionPhase.connecting;
    linkAlive = false;
    resumingSlow = false;
    if (!keepFrozenFrame) {
      hasFrame = false;
    }
  }

  void enterLive() {
    cancelTimers();
    phase = DeskSessionPhase.live;
    resumingSlow = false;
  }

  /// 进入后台热暂停态并启动本地 55s 兜底定时器（回调前由外层校验 epoch 与非 resumed）。
  int enterPaused({required void Function(int epoch) onFallbackExpire}) {
    cancelResumingSlow();
    cancelLinkAliveWatch();
    _fallbackTimer?.cancel();
    phase = DeskSessionPhase.paused;
    linkAlive = false;
    resumingSlow = false;
    final epoch = ++_pauseEpoch;
    _fallbackTimer = Timer(fallbackDuration, () {
      _fallbackTimer = null;
      if (phase != DeskSessionPhase.paused || epoch != _pauseEpoch) return;
      onFallbackExpire(epoch);
    });
    return epoch;
  }

  /// 回前台首行即取消后台兜底定时器，杜绝 55s 回调与 `resumed` 竞态误杀热恢复流。
  void cancelFallback() {
    _pauseEpoch++;
    _fallbackTimer?.cancel();
    _fallbackTimer = null;
  }

  void enterResuming({required void Function() onSlow}) {
    cancelFallback();
    cancelLinkAliveWatch();
    phase = DeskSessionPhase.resuming;
    linkAlive = false;
    resumingSlow = false;
    _resumingSlowTimer?.cancel();
    _resumingSlowTimer = Timer(resumingSlowDelay, () {
      _resumingSlowTimer = null;
      if (phase != DeskSessionPhase.resuming) return;
      resumingSlow = true;
      onSlow();
    });
  }

  /// 监控恢复后是否按时收到首个通过认证的 Mac UDP 包；超时未通时回调触发本地重选路。
  void watchLinkAlive({required void Function() onStalled}) {
    cancelLinkAliveWatch();
    final epoch = _pauseEpoch;
    _linkAliveTimer = Timer(linkAliveRetargetDelay, () {
      _linkAliveTimer = null;
      if (phase != DeskSessionPhase.resuming || linkAlive || epoch != _pauseEpoch) {
        return;
      }
      onStalled();
    });
  }

  void cancelLinkAliveWatch() {
    _linkAliveTimer?.cancel();
    _linkAliveTimer = null;
  }

  void cancelResumingSlow() {
    _resumingSlowTimer?.cancel();
    _resumingSlowTimer = null;
    resumingSlow = false;
  }

  void cancelTimers() {
    cancelFallback();
    cancelResumingSlow();
    cancelLinkAliveWatch();
  }

  /// 根据原生统计更新 `hasFrame` / `linkAlive`；若正处于 `resuming` 且收到首个认证包则立刻转入 `live`。
  /// 返回状态阶段或慢恢复指示是否发生变化（用于触发界面轻刷）。
  bool noteStats(DeskStats stats) {
    final prevPhase = phase;
    final prevHasFrame = hasFrame;
    final prevAlive = linkAlive;
    final prevSlow = resumingSlow;

    if (stats.hasFrame || stats.video) {
      hasFrame = true;
    } else if (stats.view && !stats.hasFrame) {
      // 海思 PlatformView 在 surfaceDestroyed 后上报 hasFrame=false，如实清零。
      hasFrame = false;
    }
    linkAlive = stats.linkAlive || stats.video;

    if (phase == DeskSessionPhase.resuming && linkAlive) {
      cancelResumingSlow();
      cancelLinkAliveWatch();
      phase = DeskSessionPhase.live;
    } else if (phase == DeskSessionPhase.connecting && (linkAlive || stats.video)) {
      phase = DeskSessionPhase.live;
    }

    return phase != prevPhase ||
        hasFrame != prevHasFrame ||
        linkAlive != prevAlive ||
        resumingSlow != prevSlow;
  }

  void enterFailed() {
    cancelTimers();
    phase = DeskSessionPhase.failed;
    hasFrame = false;
    linkAlive = false;
    resumeToken = null;
    pauseSupported = false;
  }

  void reset() {
    cancelTimers();
    phase = DeskSessionPhase.idle;
    pauseSupported = false;
    resumeToken = null;
    pauseGraceSec = 60;
    detachGraceSec = 20;
    hasFrame = false;
    linkAlive = false;
    resumingSlow = false;
    openedComputerKey = null;
  }

  void dispose() {
    cancelTimers();
  }
}
