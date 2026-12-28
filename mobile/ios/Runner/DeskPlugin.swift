import Flutter
import UIKit

/// 收包线程解出的帧交给纹理。一个刷新还没取走时只留最新的一张。
final class DeskTexture: NSObject, FlutterTexture {
  private let lock = NSLock()
  private let registry: FlutterTextureRegistry
  private var latest: CVPixelBuffer?
  private var pending = false
  private var overwritten = 0
  private var lastCopyMonoNs: UInt64 = 0
  private var copyGaps: [(atNs: UInt64, gapMs: Double)] = []
  private var _textureId: Int64 = -1
  private var _hasFrame = false

  var textureId: Int64 {
    lock.lock()
    defer { lock.unlock() }
    return _textureId
  }

  var hasFrame: Bool {
    lock.lock()
    defer { lock.unlock() }
    return _hasFrame
  }

  init(registry: FlutterTextureRegistry) {
    self.registry = registry
    super.init()
    let registered = registry.register(self)
    lock.lock()
    _textureId = registered
    lock.unlock()
  }

  func present(_ buffer: CVPixelBuffer) {
    var notify = false
    var tid: Int64 = -1
    lock.lock()
    if _textureId >= 0 {
      if pending {
        overwritten += 1
      }
      latest = buffer
      _hasFrame = true
      if !pending {
        pending = true
        notify = true
        tid = _textureId
      }
    }
    lock.unlock()
    if notify, tid >= 0 {
      registry.textureFrameAvailable(tid)
    }
  }

  func copyPixelBuffer() -> Unmanaged<CVPixelBuffer>? {
    let nowNs = DispatchTime.now().uptimeNanoseconds
    lock.lock()
    let buffer = latest
    pending = false
    if buffer != nil {
      if lastCopyMonoNs != 0, nowNs >= lastCopyMonoNs {
        let gapMs = Double(nowNs - lastCopyMonoNs) / 1_000_000.0
        copyGaps.append((nowNs, gapMs))
      }
      lastCopyMonoNs = nowNs
      let cutoff = nowNs > 1_000_000_000 ? nowNs - 1_000_000_000 : 0
      copyGaps.removeAll { $0.atNs < cutoff }
    }
    lock.unlock()
    guard let buffer else { return nil }
    return Unmanaged.passRetained(buffer)
  }

  func telemetry() -> (overwritten: Int, presentMaxGapMs: Double) {
    let nowNs = DispatchTime.now().uptimeNanoseconds
    let cutoff = nowNs > 1_000_000_000 ? nowNs - 1_000_000_000 : 0
    lock.lock()
    copyGaps.removeAll { $0.atNs < cutoff }
    let maxGap = copyGaps.map(\.gapMs).max() ?? 0.0
    let over = overwritten
    lock.unlock()
    return (over, maxGap)
  }

  func unregister() {
    lock.lock()
    let tid = _textureId
    guard tid >= 0 else {
      lock.unlock()
      return
    }
    _textureId = -1
    _hasFrame = false
    latest = nil
    pending = false
    copyGaps.removeAll()
    lock.unlock()
    registry.unregisterTexture(tid)
  }
}

final class DeskPlugin: NSObject, FlutterStreamHandler {
  private let textures: FlutterTextureRegistry
  private let messenger: FlutterBinaryMessenger
  private let method: FlutterMethodChannel
  private let events: FlutterEventChannel
  private let control = DispatchQueue(label: "posse.desk.control")
  /// 主线程的输入、打洞和 control 队列的 stop 都会碰到 session。只在这把锁里换引用。
  private let sessionLock = NSLock()
  private var texture: DeskTexture?
  private var session: DeskSession?
  private var sink: FlutterEventSink?
  private var generation = 0
  private var desiredPaused = false
  private var pausedByBackground = false

  init(textures: FlutterTextureRegistry, messenger: FlutterBinaryMessenger) {
    self.textures = textures
    self.messenger = messenger
    method = FlutterMethodChannel(name: "posse/desk", binaryMessenger: messenger)
    events = FlutterEventChannel(name: "posse/desk/stats", binaryMessenger: messenger)
    super.init()
  }

  deinit {
    NotificationCenter.default.removeObserver(self)
  }

  func install() {
    method.setMethodCallHandler { [weak self] call, result in
      self?.handle(call, result: result)
    }
    events.setStreamHandler(self)
    let center = NotificationCenter.default
    center.addObserver(
      self, selector: #selector(handleBackground),
      name: UIApplication.didEnterBackgroundNotification, object: nil)
    center.addObserver(
      self, selector: #selector(handleForeground),
      name: UIApplication.willEnterForegroundNotification, object: nil)
    center.addObserver(
      self, selector: #selector(handleForeground),
      name: UIApplication.didBecomeActiveNotification, object: nil)
    DeskEdges.install(messenger: messenger)
    DeskOrientation.install(messenger: messenger)
    DeskPosture.install(messenger: messenger)
    DeskPassword.install(messenger: messenger)
  }

  /// 原生层同步捕捉退后台，弥补 Flutter 异步生命周期窗口；保留 DeskTexture.latest 末帧。
  @objc private func handleBackground() {
    sessionLock.lock()
    pausedByBackground = true
    let current = session
    sessionLock.unlock()
    current?.setPaused(true)
  }

  /// 解除原生后台通知触发的暂停；若 Flutter 侧显式调用了 pause，则等 Flutter 调 resume/rekey 再放开。
  @objc private func handleForeground() {
    sessionLock.lock()
    let shouldResume = pausedByBackground && !desiredPaused
    pausedByBackground = false
    let current = session
    sessionLock.unlock()
    if shouldResume {
      current?.setPaused(false)
    }
  }

  func onListen(withArguments arguments: Any?, eventSink events: @escaping FlutterEventSink) -> FlutterError? {
    sink = events
    return nil
  }

  func onCancel(withArguments arguments: Any?) -> FlutterError? {
    sink = nil
    return nil
  }

  private func handle(_ call: FlutterMethodCall, result: @escaping FlutterResult) {
    switch call.method {
    case "start":
      startOrRekey(call.arguments, reuseTexture: false, result: result)
    case "rekey":
      startOrRekey(call.arguments, reuseTexture: true, result: result)
    case "pause":
      pause(result: result)
    case "resume":
      resume(result: result)
    case "stop":
      stop(result: result)
    case "input":
      sendInput(call.arguments, result: result)
    case "punch":
      punch(call.arguments, result: result)
    default:
      result(FlutterMethodNotImplemented)
    }
  }

  private func pause(result: @escaping FlutterResult) {
    sessionLock.lock()
    desiredPaused = true
    let current = session
    sessionLock.unlock()
    current?.setPaused(true)
    result(nil)
  }

  private func resume(result: @escaping FlutterResult) {
    sessionLock.lock()
    desiredPaused = false
    pausedByBackground = false
    let current = session
    sessionLock.unlock()
    current?.setPaused(false)
    result(nil)
  }

  private func startOrRekey(_ arguments: Any?, reuseTexture: Bool, result: @escaping FlutterResult) {
    guard
      let args = arguments as? [String: Any],
      let toPhone = bytes(args["keyToPhone"]),
      let toMac = bytes(args["keyToMac"]),
      let codec = DeskCodec(rawValue: args["codec"] as? String ?? "")
    else {
      result(FlutterError(code: "bad_args", message: "bad host, port or key", details: nil))
      return
    }
    guard toPhone.count == 32, toMac.count == 32 else {
      result(FlutterError(code: "bad_args", message: "bad key length", details: nil))
      return
    }
    let host = args["host"] as? String ?? ""
    let port = (args["port"] as? NSNumber)?.intValue ?? 0
    let tsHost = args["tsHost"] as? String ?? ""
    let tsPort = (args["tsPort"] as? NSNumber)?.intValue ?? 0
    let relayText = args["relay"] as? String ?? ""
    let relayToken = bytes(args["relayToken"])
    let nack = args["nack"] as? Bool ?? false
    control.async { [weak self] in
      guard let self else { return }
      // 解析域名（getaddrinfo）会阻塞，放在 control 队列上，不卡界面
      // 直连、内置 Tailscale 回环桥与中转均可独立为空，但不能全部为空
      var peers: [sockaddr_in] = []
      if !host.isEmpty {
        guard port > 0, port < 65536, let peer = deskResolve(host: host, port: UInt16(port)) else {
          DispatchQueue.main.async {
            result(FlutterError(code: "bad_address", message: "cannot resolve \(host)", details: nil))
          }
          return
        }
        peers.append(peer)
      }
      var tailscale: sockaddr_in?
      if !tsHost.isEmpty {
        guard tsPort > 0, tsPort < 65536, let ts = deskResolve(host: tsHost, port: UInt16(tsPort)) else {
          DispatchQueue.main.async {
            result(FlutterError(code: "bad_address", message: "cannot resolve \(tsHost)", details: nil))
          }
          return
        }
        tailscale = ts
      }
      let validRelayToken = relayToken?.count == deskRelayTokenLen ? relayToken : nil
      let relay = (relayText.isEmpty || validRelayToken == nil) ? nil : deskResolveHostPort(relayText)
      guard !peers.isEmpty || tailscale != nil || relay != nil else {
        DispatchQueue.main.async {
          result(FlutterError(code: "bad_address", message: "no address to connect to", details: nil))
        }
        return
      }
      let generation = self.stopSession()
      DispatchQueue.main.async {
        self.sessionLock.lock()
        let live = self.generation == generation
        self.sessionLock.unlock()
        guard live else {
          result(FlutterError(code: "cancelled", message: "connection cancelled", details: nil))
          return
        }
        do {
          let session = try DeskSession(
            toMobile: toPhone, toMac: toMac, peers: peers, tailscale: tailscale, relay: relay, relayToken: validRelayToken,
            codec: codec, nack: nack)
          let texture: DeskTexture
          let reusing: Bool
          if reuseTexture, let existing = self.texture, existing.textureId >= 0 {
            texture = existing
            reusing = true
          } else {
            texture = DeskTexture(registry: self.textures)
            reusing = false
          }
          session.onFrame = { [weak texture] image in
            texture?.present(image)
          }
          session.onStats = { [weak self, weak texture] stats in
            var merged = stats
            if let texture {
              let t = texture.telemetry()
              merged["overwritten"] = t.overwritten
              merged["presentMaxGapMs"] = t.presentMaxGapMs
              merged["hasFrame"] = texture.hasFrame
            } else {
              merged["hasFrame"] = false
            }
            DispatchQueue.main.async {
              self?.sink?(merged)
            }
          }
          let inBackground = UIApplication.shared.applicationState == .background
          self.sessionLock.lock()
          guard self.generation == generation else {
            self.sessionLock.unlock()
            if !reusing { texture.unregister() }
            result(FlutterError(code: "cancelled", message: "connection cancelled", details: nil))
            return
          }
          self.session = session
          self.desiredPaused = false
          self.pausedByBackground = inBackground
          self.sessionLock.unlock()
          session.start()
          if inBackground {
            session.setPaused(true)
          }
          if !reusing {
            self.texture?.unregister()
            self.texture = texture
          }
          result(texture.textureId)
        } catch DeskError.unsupportedCodec {
          result(FlutterError(code: "unsupported_codec", message: "codec not supported yet", details: nil))
        } catch {
          result(FlutterError(code: "desk", message: "cannot open the receiver", details: nil))
        }
      }
    }
  }

  private func sendInput(_ arguments: Any?, result: @escaping FlutterResult) {
    guard let plain = bytes(arguments) else {
      result(FlutterError(code: "bad_args", message: "missing input", details: nil))
      return
    }
    sessionLock.lock()
    let current = session
    sessionLock.unlock()
    current?.sendInput(plain)
    result(nil)
  }

  /// Mac 出口的公网地址（"ip:port"），由 desk.punch 换来。
  private func punch(_ arguments: Any?, result: @escaping FlutterResult) {
    guard let text = arguments as? String, let peer = deskResolveHostPort(text) else {
      result(FlutterError(code: "bad_address", message: "bad address", details: nil))
      return
    }
    sessionLock.lock()
    let current = session
    sessionLock.unlock()
    current?.punch(peer)
    result(nil)
  }

  private func stop(result: @escaping FlutterResult) {
    control.async { [weak self] in
      guard let self else {
        DispatchQueue.main.async { result(nil) }
        return
      }
      self.stopSession()
      DispatchQueue.main.async {
        self.texture?.unregister()
        self.texture = nil
        result(nil)
      }
    }
  }

  /// 在 control 队列上停掉收包线程。先摘掉引用再等线程，锁不盖住等待。
  /// 返回的代号用来认出这次停掉之后才开始的连接。
  @discardableResult
  private func stopSession() -> Int {
    sessionLock.lock()
    generation += 1
    let token = generation
    let current = session
    session = nil
    desiredPaused = false
    pausedByBackground = false
    sessionLock.unlock()
    if let current {
      current.onFrame = nil
      current.onStats = nil
      current.requestStop()
      current.waitUntilStopped()
    }
    return token
  }

  private func bytes(_ value: Any?) -> Data? {
    if let typed = value as? FlutterStandardTypedData { return typed.data }
    if let data = value as? Data { return data }
    return nil
  }
}
