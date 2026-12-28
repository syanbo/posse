import CoreMedia
import CryptoKit
import Darwin
import Foundation
import VideoToolbox

private final class DecodeStamp {
  let started: Double
  let silent: Bool
  let frame: UInt64
  let ltr: Bool
  init(_ started: Double, silent: Bool, frame: UInt64, ltr: Bool) {
    self.started = started
    self.silent = silent
    self.frame = frame
    self.ltr = ltr
  }
}

private final class DeskDecoder {
  var onImage: ((CVPixelBuffer, Double) -> Void)?
  var onDecodedLTR: ((UInt64) -> Void)?
  var onError: ((OSStatus) -> Void)?
  private var session: VTDecompressionSession?
  private var format: CMVideoFormatDescription?
  private var formatKey = Data()

  func shutdown() {
    guard let session else { return }
    VTDecompressionSessionWaitForAsynchronousFrames(session)
    VTDecompressionSessionInvalidate(session)
    self.session = nil
    format = nil
    formatKey = Data()
  }

  func push(_ unit: DeskAccessUnit) {
    let sets = parameterSets(unit.nals)
    if let sets {
      let key = sets.reduce(into: Data()) { $0.append($1) }
      if session == nil || key != formatKey {
        shutdown()
        formatKey = key
        format = makeFormat(sets)
        if let format {
          var callback = VTDecompressionOutputCallbackRecord(
            decompressionOutputCallback: deskOutputCallback,
            decompressionOutputRefCon: Unmanaged.passUnretained(self).toOpaque()
          )
          let attrs = deskImageAttributes()
          var created: VTDecompressionSession?
          var status = VTDecompressionSessionCreate(
            allocator: nil,
            formatDescription: format,
            decoderSpecification: nil,
            imageBufferAttributes: attrs,
            outputCallback: &callback,
            decompressionSessionOut: &created
          )
          if status != noErr {
            status = VTDecompressionSessionCreate(
              allocator: nil,
              formatDescription: format,
              decoderSpecification: nil,
              imageBufferAttributes: nil,
              outputCallback: &callback,
              decompressionSessionOut: &created
            )
          }
          if status == noErr {
            session = created
            if let created {
              VTSessionSetProperty(
                created,
                key: kVTDecompressionPropertyKey_RealTime,
                value: kCFBooleanTrue
              )
            }
          }
        }
      }
    }
    guard let session else { return }
    let slices = unit.nals.filter {
      let kind = nalType($0)
      return kind != 32 && kind != 33 && kind != 34 && kind != 35
    }
    guard !slices.isEmpty, let sample = sampleBuffer(slices, format: format) else { return }
    let stamp = DecodeStamp(
      deskMonoSeconds(),
      silent: unit.silent,
      frame: unit.frame,
      ltr: unit.ltr
    )
    let ref = Unmanaged.passRetained(stamp).toOpaque()
    var flags = VTDecodeInfoFlags()
    let decodeFlags: VTDecodeFrameFlags = unit.silent
      ? [._EnableAsynchronousDecompression, ._DoNotOutputFrame]
      : ._EnableAsynchronousDecompression
    let status = VTDecompressionSessionDecodeFrame(
      session,
      sampleBuffer: sample,
      flags: decodeFlags,
      frameRefcon: ref,
      infoFlagsOut: &flags
    )
    if status != noErr {
      Unmanaged<DecodeStamp>.fromOpaque(ref).release()
      onError?(status)
    }
  }
}

private func deskOutputCallback(
  _ refcon: UnsafeMutableRawPointer?,
  _ source: UnsafeMutableRawPointer?,
  _ status: OSStatus,
  _ flags: VTDecodeInfoFlags,
  _ image: CVImageBuffer?,
  _ pts: CMTime,
  _ duration: CMTime
) {
  let stamp = source.map { Unmanaged<DecodeStamp>.fromOpaque($0).takeRetainedValue() }
  guard let refcon else { return }
  let decoder = Unmanaged<DeskDecoder>.fromOpaque(refcon).takeUnretainedValue()
  if status != noErr {
    decoder.onError?(status)
    return
  }
  if let stamp, stamp.ltr {
    decoder.onDecodedLTR?(stamp.frame)
  }
  if stamp?.silent == true { return }
  let ms = stamp.map { (deskMonoSeconds() - $0.started) * 1000 } ?? 0
  guard let image else { return }
  decoder.onImage?(image, ms)
}

/// Flutter 的纹理直接吃 420v，和编码器交出来的一样，解码器不必再转成 BGRA。
private func deskImageAttributes() -> CFDictionary {
  [
    kCVPixelBufferPixelFormatTypeKey: NSNumber(value: kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange),
    kCVPixelBufferIOSurfacePropertiesKey: [:] as CFDictionary,
    kCVPixelBufferMetalCompatibilityKey: true,
  ] as CFDictionary
}

private func parameterSets(_ nals: [Data]) -> [Data]? {
  var vps: Data?
  var sps: Data?
  var pps: Data?
  for nal in nals {
    switch nalType(nal) {
    case 32 where vps == nil: vps = nal
    case 33 where sps == nil: sps = nal
    case 34 where pps == nil: pps = nal
    default: break
    }
  }
  guard let vps, let sps, let pps else { return nil }
  return [vps, sps, pps]
}

private func makeFormat(_ sets: [Data]) -> CMVideoFormatDescription? {
  let copies: [(UnsafeMutablePointer<UInt8>, Int)] = sets.map { data in
    let pointer = UnsafeMutablePointer<UInt8>.allocate(capacity: data.count)
    data.copyBytes(to: pointer, count: data.count)
    return (pointer, data.count)
  }
  defer { copies.forEach { $0.0.deallocate() } }
  var pointers = copies.map { UnsafePointer($0.0) }
  var sizes = copies.map { $0.1 }
  var format: CMVideoFormatDescription?
  let status = CMVideoFormatDescriptionCreateFromHEVCParameterSets(
    allocator: nil,
    parameterSetCount: pointers.count,
    parameterSetPointers: &pointers,
    parameterSetSizes: &sizes,
    nalUnitHeaderLength: 4,
    extensions: nil,
    formatDescriptionOut: &format
  )
  return status == noErr ? format : nil
}

private func sampleBuffer(_ nals: [Data], format: CMVideoFormatDescription?) -> CMSampleBuffer? {
  guard let format else { return nil }
  var avcc = Data()
  for nal in nals {
    var len = UInt32(nal.count).bigEndian
    withUnsafeBytes(of: &len) { avcc.append(contentsOf: $0) }
    avcc.append(nal)
  }
  var block: CMBlockBuffer?
  guard
    CMBlockBufferCreateWithMemoryBlock(
      allocator: nil,
      memoryBlock: nil,
      blockLength: avcc.count,
      blockAllocator: nil,
      customBlockSource: nil,
      offsetToData: 0,
      dataLength: avcc.count,
      flags: 0,
      blockBufferOut: &block
    ) == noErr,
    let block
  else { return nil }
  avcc.withUnsafeBytes { raw in
    _ = CMBlockBufferReplaceDataBytes(
      with: raw.baseAddress!,
      blockBuffer: block,
      offsetIntoDestination: 0,
      dataLength: avcc.count
    )
  }
  var sample: CMSampleBuffer?
  var sizes = [avcc.count]
  var timing = CMSampleTimingInfo(
    duration: .invalid,
    presentationTimeStamp: .zero,
    decodeTimeStamp: .invalid
  )
  guard
    CMSampleBufferCreateReady(
      allocator: nil,
      dataBuffer: block,
      formatDescription: format,
      sampleCount: 1,
      sampleTimingEntryCount: 1,
      sampleTimingArray: &timing,
      sampleSizeEntryCount: 1,
      sampleSizeArray: &sizes,
      sampleBufferOut: &sample
    ) == noErr
  else { return nil }
  return sample
}

/// 专门的线程收 UDP。视频包在这里解密、拆 RTP、交给硬解，不经 Dart。
final class DeskSession {
  /// 解出一帧（VideoToolbox 的回调线程）、出一份统计（收包线程）时调；主线程开始前设上，控制队列停止时清掉。
  /// 读写都只在 callbackLock 里拷一下引用，回调本身在锁外调：解码线程不会去等控制队列
  var onFrame: ((CVPixelBuffer) -> Void)? {
    get { callbackLock.withLock { frameCallback } }
    set { callbackLock.withLock { frameCallback = newValue } }
  }
  var onStats: (([String: Any]) -> Void)? {
    get { callbackLock.withLock { statsCallback } }
    set { callbackLock.withLock { statsCallback = newValue } }
  }
  private let callbackLock = NSLock()
  private var frameCallback: ((CVPixelBuffer) -> Void)?
  private var statsCallback: (([String: Any]) -> Void)?

  private let keys: DeskKeys
  /// 直连候选（局域网等）、内置 Tailscale 回环桥和中转，hello 发给全部；收到 Mac 的包后只回给那条路。
  private let candidates: [sockaddr_in]
  private let tailscale: sockaddr_in?
  private let relay: sockaddr_in?
  private let relayToken: Data
  /// Mac 最近一次发包来的地址，ioLock 保护。Mac 优先直连，手机跟着它走
  private var active: sockaddr_in?
  private var activeAt: Double = 0
  private let decoder = DeskDecoder()
  private let replay = DeskReplay()
  private var core: DeskReceiverCore!
  private let flag = NSLock()
  private let statsLock = NSLock()
  private let joined = DispatchSemaphore(value: 0)
  private let pauseWake = DispatchSemaphore(value: 0)

  private var thread: Thread?
  private var stopped = false
  private var paused = false
  private var needReset = false
  private var didJoin = false
  private var sendN: UInt64 = 0
  private var silentDecoded = 0
  private var confirmedLTRFrame: UInt64 = 0
  private var decodeErrors = 0
  private var decoderBroken = false
  /// 最近一次解开 Mac 的包（画面或每秒一次的 beat）的时刻，只在收包线程读写
  private var heardAt: Double = 0
  private var gotVideo = false
  private var linkAlive = false
  private var hasStartedOnce = false
  private var videoRate = DeskRate()
  /// 拼成整帧交给解码器的时刻和解码出来的时刻：两个帧率差得多说明解码跟不上
  private var receivedAt: [Double] = []
  private var decodedAt: [Double] = []
  private var decodeMs: [(Double, Double)] = []
  /// 显示的读数照 Moonlight 每满 1 秒换一次，统计还是按 0.2 秒推（输入确认号、路径要及时）。
  /// shownAt 从第一帧解出来算起，为零时还没有一整秒的数，帧率给 -1
  private var shownAt: Double = 0
  private var shown = DeskShown()
  private var pictureWidth = 0
  private var pictureHeight = 0
  /// 经中转探测到的这个 socket 的公网地址，报给 Dart 去和 Mac 交换、打洞。只在收包线程上读写
  private var publicAddr: String?
  private var probes = 0
  private let ioLock = NSLock()
  private var socketFd: Int32 = -1
  /// 打洞的目标（Mac 出口的公网地址），ioLock 保护。punchUntil 之前 hello、report 也抄送一份过去
  private var punchPeer: sockaddr_in?
  private var punchUntil: Double = 0

  /// 两把密钥由 Dart 用会话密钥派生好。这里不再做 HKDF。
  init(
    toMobile: Data, toMac: Data, peers: [sockaddr_in], tailscale: sockaddr_in? = nil,
    relay: sockaddr_in?, relayToken: Data?, codec: DeskCodec, nack: Bool
  ) throws {
    guard toMobile.count == 32, toMac.count == 32 else { throw DeskError.badAddress }
    let hasValidRelay = relay != nil && (relayToken?.count == deskRelayTokenLen)
    guard !peers.isEmpty || tailscale != nil || hasValidRelay else { throw DeskError.badAddress }
    guard let depacketizer = makeDepacketizer(codec) else { throw DeskError.unsupportedCodec }
    keys = DeskKeys(
      toMobile: SymmetricKey(data: toMobile),
      toMac: SymmetricKey(data: toMac)
    )
    self.tailscale = tailscale
    var all = peers
    if let tailscale {
      all.append(tailscale)
    }
    if let relay, let relayToken, relayToken.count == deskRelayTokenLen {
      self.relay = relay
      self.relayToken = relayToken
      all.append(relay)
    } else {
      self.relay = nil
      self.relayToken = Data()
    }
    candidates = all
    self.core = DeskReceiverCore(
      depacketizer: depacketizer,
      nack: nack,
      sendPacket: { [weak self] kind, plain in
        self?.send(kind, plain)
      },
      deliverUnits: { [weak self] units, _ in
        self?.flushUnits(units)
      },
      monoUsFn: deskMonoUs,
      monoSecondsFn: deskMonoSeconds
    )
    self.core.onFrameRollback = { [weak self] frame in
      guard let self else { return false }
      self.statsLock.lock()
      let rolledBack = frame <= self.core.lastGoodFrame || frame <= self.confirmedLTRFrame
      if rolledBack {
        self.confirmedLTRFrame = 0
      }
      self.statsLock.unlock()
      return rolledBack
    }
    decoder.onImage = { [weak self] image, ms in
      self?.noteDecoded(image, ms: ms)
    }
    decoder.onDecodedLTR = { [weak self] frame in
      self?.noteDecodedLTR(frame)
    }
    decoder.onError = { [weak self] _ in
      self?.noteDecodeError()
    }
  }

  /// 明文已经是 EncodeInput 的布局。和 hello 共用发送计数器，可以从任意线程调用。
  func sendInput(_ plain: Data) {
    send(deskKindInput, plain)
  }

  /// 向 Mac 出口的公网地址打洞：几秒内连发打洞包，同时把 hello、report 也发过去。
  /// Mac 从这个地址解开手机的包就改发直连，手机收到后跟着走（noteActive）。可以从任意线程调用。
  func punch(_ peer: sockaddr_in) {
    ioLock.lock()
    punchPeer = peer
    punchUntil = deskMonoSeconds() + 4
    ioLock.unlock()
  }

  func start() {
    let thread = Thread { [weak self] in self?.loop() }
    thread.name = "posse.desk"
    self.thread = thread
    thread.start()
  }

  func requestStop() {
    flag.lock()
    stopped = true
    flag.unlock()
    pauseWake.signal()
  }

  func setPaused(_ value: Bool) {
    flag.lock()
    let wake: Bool
    if value {
      paused = true
      wake = false
    } else if paused {
      paused = false
      needReset = true
      wake = true
    } else {
      wake = false
    }
    flag.unlock()
    if wake {
      pauseWake.signal()
    }
  }

  func waitUntilStopped() {
    flag.lock()
    if didJoin || thread == nil {
      flag.unlock()
      return
    }
    flag.unlock()
    joined.wait()
    flag.lock()
    didJoin = true
    flag.unlock()
  }

  private func takeFlags() -> (stopped: Bool, paused: Bool, reset: Bool) {
    flag.lock()
    defer { flag.unlock() }
    let reset = needReset
    needReset = false
    return (stopped, paused, reset)
  }

  /// 重新 hello。同密钥恢复时保留 replay 窗口（Mac 侧 sendN 单调递增不归零）；仅首次启动清空。
  private func prepareForPeer(resetReplay: Bool) {
    ioLock.lock()
    active = nil
    punchPeer = nil
    punchUntil = 0
    ioLock.unlock()
    publicAddr = nil
    probes = 0
    gotVideo = false
    linkAlive = false
    if resetReplay {
      replay.reset()
    }
    core.reset()
    silentDecoded = 0
    statsLock.lock()
    confirmedLTRFrame = 0
    decodeErrors = 0
    decoderBroken = false
    videoRate.reset()
    receivedAt.removeAll(keepingCapacity: true)
    decodedAt.removeAll(keepingCapacity: true)
    decodeMs.removeAll(keepingCapacity: true)
    shownAt = 0
    shown = DeskShown()
    statsLock.unlock()
  }

  private func loop() {
    var fd: Int32 = -1
    defer {
      decoder.shutdown()
      let open = takeSocket()
      if open >= 0 { close(open) }
      joined.signal()
    }
    var nextHello: Double = 0
    var nextRegister: Double = 0
    var nextReport: Double = 0
    var nextKey: Double = 0
    var nextStats: Double = 0
    var nextProbe: Double = 0
    var nextPunch: Double = 0
    var buf = [UInt8](repeating: 0, count: 2048)
    while true {
      let state = takeFlags()
      if state.stopped { break }
      if state.paused {
        if fd >= 0 {
          closeSocket(fd)
          fd = -1
        }
        // 退后台释放硬解器（DeskTexture.latest 冻结末帧保留），改用信号量阻塞替代 50ms 轮询。
        decoder.shutdown()
        linkAlive = false
        gotVideo = false
        pauseWake.wait()
        continue
      }
      if fd < 0 || state.reset {
        if fd >= 0 { closeSocket(fd) }
        fd = openSocket()
        if fd < 0 {
          Thread.sleep(forTimeInterval: 0.2)
          continue
        }
        adoptSocket(fd)
        prepareForPeer(resetReplay: !hasStartedOnce)
        hasStartedOnce = true
        let now = deskMonoSeconds()
        nextHello = now
        nextRegister = now
        nextReport = now
        nextKey = now
        nextStats = now
      }
      let now = deskMonoSeconds()
      if takeDecoderBroken() {
        // iOS 后台挂起等场景会导致 VideoToolbox 会话失效（如 -12903），
        // 必须主动销毁旧会话并清空 formatKey，待下一帧带参数集的 IDR 重建硬解器。
        decoder.shutdown()
        core.markDecoderBroken()
      }
      let newlyConfirmedLTR = syncConfirmedLTRFrame()
      if newlyConfirmedLTR {
        sendReport()
        nextReport = now + 0.1
      }
      if relay != nil, now >= nextRegister {
        registerRelay()
        nextRegister = now + 5
      }
      // 画面经中转到了才探测：局域网通着不用打洞。探测几次没回就算了
      if relay != nil, publicAddr == nil, probes < 6, now >= nextProbe, gotVideo, path() == "relay" {
        sendControl(deskRelayProbe(), toRelay: true)
        probes += 1
        nextProbe = now + 0.5
      }
      if now >= nextPunch, let peer = punchTarget(now) {
        sendControl(deskRelayPunch(), to: peer)
        nextPunch = now + 0.05
      }
      if !gotVideo, now >= nextHello {
        send(deskKindHello, Data())
        nextHello = now + 0.1
      }
      if now >= nextReport {
        sendReport()
        nextReport = now + 0.1
      }
      // 进来时多半赶不上开头那个关键帧，参数集还没有，先要一张。丢包之后也走这里。
      if core.waitingKey, now >= nextKey || core.nextKeyNow {
        core.nextKeyNow = false
        send(deskKindKeyframe, Data())
        nextKey = now + 0.2
      }
      if now >= nextStats {
        emitStats(now)
        nextStats = now + 0.2
      }
      core.serviceMissing(now)
      var from = sockaddr_in()
      var fromLen = socklen_t(MemoryLayout<sockaddr_in>.size)
      let n = withUnsafeMutablePointer(to: &from) { pointer in
        pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) {
          recvfrom(fd, &buf, buf.count, 0, $0, &fromLen)
        }
      }
      if n <= 0 { continue }
      // 中转的回执、探测回包和 Mac 的打洞包都不是 desk 包
      if n >= 4, buf[0] == 0x48, buf[1] == 0x52, buf[2] == 0x59, buf[3] == 0x31 {
        if let relay, deskSameAddr(from, relay),
          let addr = deskParseRelayProbeReply(Data(buf[0 ..< n]))
        {
          publicAddr = addr
          emitStats(deskMonoSeconds())
        }
        continue
      }
      let opened = buf.withUnsafeBytes { raw -> (UInt8, UInt64, Data)? in
        let slice = UnsafeRawBufferPointer(start: raw.baseAddress, count: n)
        return deskOpen(keys.toMobile, deskDirToMobile, slice)
      }
      guard let opened else { continue }
      if !replay.accept(opened.1) { continue }
      let rxNow = deskMonoSeconds()
      let becameAlive = !linkAlive
      linkAlive = true
      heardAt = rxNow
      noteActive(from)
      if opened.0 == deskKindBeat {
        core.noteBeat(opened.2)
        emitStats(rxNow)
        continue
      }
      if becameAlive {
        emitStats(rxNow)
      }
      if opened.0 == deskKindTail {
        core.noteTail(opened.2, at: rxNow)
        continue
      }
      if opened.0 == deskKindParity {
        core.noteParity(opened.2, at: rxNow)
        continue
      }
      if opened.0 != deskKindVideo { continue }
      gotVideo = true
      guard opened.2.count >= 29 else { continue }
      core.receive(opened.2, at: rxNow)
    }
  }

  /// 同一次收包/drain 拼出多帧时，前 count-1 帧静默推进参考链、仅最后一帧输出上屏。
  private func flushUnits(_ ready: [DeskAccessUnit]) {
    guard !ready.isEmpty else { return }
    var units = ready
    let now = deskMonoSeconds()
    let lastIndex = units.count - 1
    for i in 0 ..< units.count {
      if i < lastIndex {
        units[i].silent = true
        silentDecoded += 1
      }
      noteVideo(units[i], now: now)
      decoder.push(units[i])
    }
  }

  private func sendReport() {
    core.buildAndSendReport {
      _ = self.syncConfirmedLTRFrame()
    }
  }

  private func send(_ kind: UInt8, _ plain: Data) {
    ioLock.lock()
    defer { ioLock.unlock() }
    guard socketFd >= 0 else { return }
    sendN += 1
    guard let packet = try? deskSeal(keys.toMac, deskDirToMac, kind, sendN, plain) else { return }
    // 2 秒没收到 Mac 的包就当路断了，重新发给全部候选，Mac 从哪条收到就从哪条回
    let now = deskMonoSeconds()
    if let active, now - activeAt < 2 {
      sendRaw(packet, to: active)
    } else {
      for dest in candidates { sendRaw(packet, to: dest) }
    }
    if let peer = punchPeer, now < punchUntil, active.map({ !deskSameAddr($0, peer) }) ?? true {
      sendRaw(packet, to: peer)
    }
  }

  /// 还在打洞期间返回目标。
  private func punchTarget(_ now: Double) -> sockaddr_in? {
    ioLock.lock()
    defer { ioLock.unlock() }
    guard let peer = punchPeer, now < punchUntil else { return nil }
    return peer
  }

  /// 画面现在走哪条路：lan（局域网等直连地址）、tailscale（内置 Tailscale 回环桥）、relay、punched（打洞直连），还没收到为空。
  private func path() -> String? {
    ioLock.lock()
    defer { ioLock.unlock() }
    guard let active, deskMonoSeconds() - activeAt < 2 else { return nil }
    if let relay, deskSameAddr(active, relay) { return "relay" }
    if let tailscale, deskSameAddr(active, tailscale) { return "tailscale" }
    if let peer = punchPeer, deskSameAddr(active, peer) { return "punched" }
    return "lan"
  }

  /// 不加密的控制包（探测、打洞）。
  private func sendControl(_ packet: Data, toRelay: Bool = false, to dest: sockaddr_in? = nil) {
    ioLock.lock()
    defer { ioLock.unlock() }
    guard socketFd >= 0, let dest = toRelay ? relay : dest else { return }
    sendRaw(packet, to: dest)
  }

  /// 调用方持有 ioLock。
  private func sendRaw(_ packet: Data, to dest: sockaddr_in) {
    var dest = dest
    let fd = socketFd
    packet.withUnsafeBytes { raw in
      _ = withUnsafePointer(to: &dest) { pointer in
        pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) {
          sendto(fd, raw.baseAddress, raw.count, 0, $0, socklen_t(MemoryLayout<sockaddr_in>.size))
        }
      }
    }
  }

  /// 向中转登记：明文，'HRY1'、身份 2、16 字节令牌。兼当保活，换网络后中转靠它更新地址。
  private func registerRelay() {
    guard let relay else { return }
    let packet = deskRelayRegister(token: relayToken)
    ioLock.lock()
    defer { ioLock.unlock() }
    guard socketFd >= 0 else { return }
    sendRaw(packet, to: relay)
  }

  private func noteActive(_ from: sockaddr_in) {
    ioLock.lock()
    defer { ioLock.unlock() }
    let punched = punchPeer.map { deskSameAddr($0, from) } ?? false
    guard punched || candidates.contains(where: { deskSameAddr($0, from) }) else { return }
    active = from
    activeAt = deskMonoSeconds()
  }

  private func adoptSocket(_ fd: Int32) {
    ioLock.lock()
    let old = socketFd
    socketFd = fd
    ioLock.unlock()
    if old >= 0 && old != fd { close(old) }
  }

  /// 把描述符从发送路径摘掉。调用方负责 close。
  private func takeSocket() -> Int32 {
    ioLock.lock()
    let current = socketFd
    socketFd = -1
    ioLock.unlock()
    return current
  }

  private func closeSocket(_ fd: Int32) {
    let current = takeSocket()
    if current >= 0 { close(current) }
    if fd >= 0 && fd != current { close(fd) }
  }

  /// 码率只算视频本身：RTP 头、加密开销、重复的补发都不算，和 Moonlight 一样按帧的长度记。
  private func noteVideo(_ unit: DeskAccessUnit, now: Double) {
    let bytes = unit.nals.reduce(0) { $0 + $1.count }
    statsLock.lock()
    videoRate.add(bytes, at: now)
    receivedAt.append(now)
    receivedAt.removeAll { now - $0 > 2 }
    statsLock.unlock()
  }

  private func noteDecodedLTR(_ frame: UInt64) {
    statsLock.lock()
    if frame > confirmedLTRFrame {
      confirmedLTRFrame = frame
    }
    statsLock.unlock()
  }

  /// 同步解码回调确认无错的 LTR 帧号；首次从未确认变为已确认时返回 true 以触发立刻汇报。
  private func syncConfirmedLTRFrame() -> Bool {
    statsLock.lock()
    let confirmed = confirmedLTRFrame
    statsLock.unlock()
    if confirmed > core.lastGoodFrame {
      let first = core.lastGoodFrame == 0
      core.lastGoodFrame = confirmed
      return first
    }
    return false
  }

  private func noteDecodeError() {
    statsLock.lock()
    decodeErrors += 1
    decoderBroken = true
    statsLock.unlock()
  }

  private func takeDecoderBroken() -> Bool {
    statsLock.lock()
    let broken = decoderBroken
    decoderBroken = false
    statsLock.unlock()
    return broken
  }

  private func noteDecoded(_ image: CVPixelBuffer, ms: Double) {
    let now = deskMonoSeconds()
    statsLock.lock()
    if shownAt == 0 { shownAt = now }
    decodedAt.append(now)
    decodeMs.append((now, ms))
    decodedAt.removeAll { now - $0 > 2 }
    decodeMs.removeAll { now - $0.0 > 2 }
    pictureWidth = CVPixelBufferGetWidth(image)
    pictureHeight = CVPixelBufferGetHeight(image)
    statsLock.unlock()
    onFrame?(image)
  }

  private func emitStats(_ now: Double) {
    statsLock.lock()
    if shownAt > 0, now - shownAt >= 1 {
      shownAt = now
      let samples = decodeMs.filter { now - $0.0 <= 1 }.map(\.1).sorted()
      shown = DeskShown(
        fps: Double(decodedAt.filter { now - $0 <= 1 }.count),
        received: Double(receivedAt.filter { now - $0 <= 1 }.count),
        bitrate: videoRate.average(at: now),
        peak: videoRate.peak(at: now),
        // Mac 只在画面变了时出帧，1 秒没新帧是画面没动，不是卡了。前提是 Mac 的包（至少每秒一次的 beat）
        // 还在来、也不在等关键帧：断网或丢包等关键帧时画面也不动，那是卡住
        still: (decodedAt.last.map { now - $0 > 1 } ?? false) && !core.waitingKey && now - heardAt < 2.5,
        decodeMs: samples.isEmpty ? 0 : samples[samples.count / 2])
    }
    let show = shown
    let width = pictureWidth
    let height = pictureHeight
    let errs = decodeErrors
    statsLock.unlock()
    var stats: [String: Any] = [
      "fps": show.fps,
      "received": show.received,
      "bitrate": show.bitrate,
      "peak": show.peak,
      "still": show.still,
      "loss": Int(core.lossTotal),
      "decodeMs": show.decodeMs,
      "decodeErrors": errs,
      "recoveries": core.recoveries,
      "ltrRecoveries": core.ltrRecoveries,
      "parityRecovered": core.parityRecovered,
      "silentDecoded": silentDecoded,
      "rttMs": core.rtt * 1000.0,
      "hasMeasuredRtt": core.hasMeasuredRtt,
      "width": width,
      "height": height,
      "video": gotVideo,
      "linkAlive": linkAlive,
      "ack": core.inputAck,
    ]
    if let publicAddr { stats["public"] = publicAddr }
    if let path = path() { stats["path"] = path }
    onStats?(stats)
  }

  private func openSocket() -> Int32 {
    let fd = socket(AF_INET, SOCK_DGRAM, 0)
    if fd < 0 { return -1 }
    var addr = sockaddr_in()
    addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
    addr.sin_family = sa_family_t(AF_INET)
    addr.sin_port = 0
    addr.sin_addr.s_addr = INADDR_ANY
    let bound = withUnsafePointer(to: &addr) { pointer in
      pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) {
        bind(fd, $0, socklen_t(MemoryLayout<sockaddr_in>.size))
      }
    }
    if bound != 0 {
      close(fd)
      return -1
    }
    // 没包来时也要醒得勤一点：2.5 ms 唤醒粒度确保奇偶宽限到期、备份 NACK 与紧凑重试按时触发
    var timeout = timeval(tv_sec: 0, tv_usec: 2_500)
    setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &timeout, socklen_t(MemoryLayout<timeval>.size))
    // 默认接收缓冲很小，关键帧连续十几个包会在套接字里被丢掉。
    var buffer: Int32 = 1 << 20
    setsockopt(fd, SOL_SOCKET, SO_RCVBUF, &buffer, socklen_t(MemoryLayout<Int32>.size))
    var one: Int32 = 1
    setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))
    return fd
  }
}
