import 'dart:async';
import 'dart:io';

import 'package:flutter/services.dart';

import 'keys.dart';

/// 原生层每 200 ms 推一次。帧率是最近一秒的帧数；码率是比特每秒、只算视频本身，平均取最近 2 秒，
/// 峰值是 10 秒里最满的 250 ms；丢包和解码耗时是从开看以来的累计和最近一秒的中位数。
class DeskStats {
  const DeskStats({
    this.fps = 0,
    this.received = 0,
    this.still = false,
    this.bitrate = 0,
    this.peak = 0,
    this.loss = 0,
    this.decodeMs = 0,
    this.recoveries = 0,
    this.rttMs = 0,
    this.hasMeasuredRtt = false,
    this.width = 0,
    this.height = 0,
    this.video = false,
    this.hasFrame = false,
    this.linkAlive = false,
    this.ack = 0,
    this.public,
    this.path,
    this.view = false,
  });

  /// 解码出来的帧率。
  final double fps;

  /// 收到、拼成整帧的帧率，比 fps 高得多说明解码跟不上。
  final double received;

  /// 1 秒以上没有新帧：Mac 只在画面变了时出帧，这是画面没动。
  final bool still;

  final double bitrate;
  final double peak;
  final int loss;
  final double decodeMs;
  final int recoveries;

  /// UDP 视频流通道测得的往返延迟（毫秒）；仅 [hasMeasuredRtt] 为真时有效。
  final double rttMs;
  final bool hasMeasuredRtt;

  /// 视频流自身测得的往返延迟；尚未收到有效回显时为空。
  Duration? get rtt => hasMeasuredRtt && rttMs.isFinite && rttMs >= 0
      ? Duration(milliseconds: rttMs.round())
      : null;

  final int width;
  final int height;
  final bool video;

  /// 原生纹理是否已缓存过至少一帧有效画面（退后台暂停与 rekey 期间保留，仅 stop/销毁清空）。
  final bool hasFrame;

  /// 本轮启动或恢复后是否已收到首个通过 AEAD 认证的 Mac 包（视频、心跳或回显均可）。
  final bool linkAlive;

  /// beat 里已经执行到的必达事件序号。
  final int ack;

  /// 画面经中转到达后，中转看到的接收 socket 的公网地址（ip:port），拿去和 Mac 交换、打洞。
  final String? public;

  /// 画面走哪条路：lan、tailscale（内置 Tailscale 回环桥）、relay、punched（打洞直连），还没有画面时为空。
  final String? path;

  /// 安卓上画面画在平台视图（`posse/desk/view`）而不是纹理上：有的解码器不认纹理的 Surface。
  final bool view;

  static DeskStats parse(Object? raw) {
    final map = raw is Map ? raw : const {};
    double n(Object? value) => value is num ? value.toDouble() : 0;
    int i(Object? value) => value is num ? value.toInt() : 0;
    return DeskStats(
      fps: n(map['fps']),
      received: n(map['received']),
      still: map['still'] == true,
      bitrate: n(map['bitrate']),
      peak: n(map['peak']),
      loss: i(map['loss']),
      decodeMs: n(map['decodeMs']),
      recoveries: i(map['recoveries']),
      rttMs: n(map['rttMs']),
      hasMeasuredRtt: map['hasMeasuredRtt'] == true,
      width: i(map['width']),
      height: i(map['height']),
      video: map['video'] == true,
      hasFrame: map.containsKey('hasFrame')
          ? map['hasFrame'] == true
          : map['video'] == true,
      linkAlive: map.containsKey('linkAlive')
          ? map['linkAlive'] == true
          : map['video'] == true,
      ack: i(map['ack']),
      public: map['public'] is String ? map['public'] as String : null,
      path: map['path'] is String ? map['path'] as String : null,
      view: map['view'] == true,
    );
  }
}

String deskBitrate(double bps) {
  if (bps >= 1000000) return '${(bps / 1000000).toStringAsFixed(1)} Mbps';
  if (bps >= 1000) return '${(bps / 1000).toStringAsFixed(0)} kbps';
  return '${bps.toStringAsFixed(0)} bps';
}

/// 换成字节每秒，好和测速软件的 MB/s 对上。
String deskByteRate(double bps) {
  final bytes = bps / 8;
  if (bytes >= 1000000) return '${(bytes / 1000000).toStringAsFixed(1)} MB/s';
  return '${(bytes / 1000).toStringAsFixed(0)} KB/s';
}

/// 现在连着的地址里的主机。桌面 UDP 不走 WebSocket 那个端口。
String? deskHostOf(String? url) {
  if (url == null || url.isEmpty) return null;
  final uri = Uri.tryParse(url);
  if (uri == null || uri.host.isEmpty) return null;
  return uri.host;
}

/// 有原生的桌面插件：iOS 和安卓。测试里是 false，页面不去解析域名、不调插件。
bool get deskSupported => Platform.isIOS || Platform.isAndroid;

/// 视频包不到 Dart。这里把主机、端口和派生好的两把密钥交给插件，输入明文也从这里发出。
class DeskReceiver {
  DeskReceiver({MethodChannel? channel, EventChannel? events})
    : _channel = channel ?? const MethodChannel('posse/desk'),
      _events = events ?? const EventChannel('posse/desk/stats');

  final MethodChannel _channel;
  final EventChannel _events;

  Stream<DeskStats>? _stats;

  Stream<DeskStats> stats() =>
      _stats ??= _events.receiveBroadcastStream().map(DeskStats.parse);

  /// host 是直连地址，经隧道连着又找不到局域网地址时为空；tsHost/tsPort 是内置 Tailscale
  /// 回环 UDP 桥地址（127.0.0.1:localPort），原生层会将其识别为独立的 tailscale 候选与线路名；
  /// nack 是电脑认缺包点名补发（ready 里的 nack），旧电脑不认，缺包直接要关键帧。
  Future<int> start({
    String? host,
    int? port,
    String? tsHost,
    int? tsPort,
    String? relay,
    Uint8List? relayToken,
    required Uint8List keyToPhone,
    required Uint8List keyToMac,
    DeskCodec codec = DeskCodec.hevc,
    bool nack = false,
  }) async {
    final id = await _channel.invokeMethod<int>('start', {
      'host': ?host,
      'port': ?port,
      'tsHost': ?tsHost,
      'tsPort': ?tsPort,
      'relay': ?relay,
      'relayToken': ?relayToken,
      'keyToPhone': keyToPhone,
      'keyToMac': keyToMac,
      'codec': codec.name,
      'nack': nack,
    });
    if (id == null) throw StateError('desk start returned no texture');
    return id;
  }

  /// 复用既有原生纹理原地重建收包会话（换钥、重选路或跨连接 desk.resume 时避免黑屏闪烁）。
  Future<int> rekey({
    String? host,
    int? port,
    String? tsHost,
    int? tsPort,
    String? relay,
    Uint8List? relayToken,
    required Uint8List keyToPhone,
    required Uint8List keyToMac,
    DeskCodec codec = DeskCodec.hevc,
    bool nack = false,
  }) async {
    final id = await _channel.invokeMethod<int>('rekey', {
      'host': ?host,
      'port': ?port,
      'tsHost': ?tsHost,
      'tsPort': ?tsPort,
      'relay': ?relay,
      'relayToken': ?relayToken,
      'keyToPhone': keyToPhone,
      'keyToMac': keyToMac,
      'codec': codec.name,
      'nack': nack,
    });
    if (id == null) throw StateError('desk rekey returned no texture');
    return id;
  }

  /// 退后台暂停收包与解码，保留纹理末帧不注销。
  Future<void> pause() => _channel.invokeMethod<void>('pause');

  /// 回前台同密钥恢复收包与解码。
  Future<void> resume() => _channel.invokeMethod<void>('resume');

  /// 一条已经编好的 input 明文。插件加密后发给 Mac。
  Future<void> sendInput(Uint8List plain) =>
      _channel.invokeMethod<void>('input', plain);

  /// 向 Mac 出口的公网地址（ip:port）打洞，见 desk.punch。
  Future<void> punch(String addr) => _channel.invokeMethod<void>('punch', addr);

  Future<void> stop() => _channel.invokeMethod<void>('stop');
}

/// 顶边和底边的系统手势延后。只在 iOS 插件里有实现，安卓靠沉浸模式：边缘第一下只唤出系统栏。
class DeskEdges {
  DeskEdges({MethodChannel? channel})
    : _channel = channel ?? const MethodChannel('posse/desk/edges');

  final MethodChannel _channel;

  Future<void> set(bool defer) async {
    try {
      await _channel.invokeMethod<void>('set', defer);
    } on MissingPluginException {
      // 安卓没有这个开关。
    } on PlatformException {
      // 根控制器还没接上时不挡离开页面。
    }
  }
}
