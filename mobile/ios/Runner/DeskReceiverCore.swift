import Foundation

/// 远程桌面视频接收、重排、奇偶 0-RTT 还原、NACK、跳帧恢复与报告生成纯逻辑状态机。
/// 零 socket / VideoToolbox / UIKit 依赖，供 DeskSession 与 CLI 回放单测共用。
final class DeskReceiverCore {
  private let nack: Bool
  private let depacketizer: DeskDepacketizer
  private let sendPacket: (UInt8, Data) -> Void
  private let deliverUnits: ([DeskAccessUnit], Double) -> Void
  private let monoUsFn: () -> UInt64
  private let monoSecondsFn: () -> Double

  private var held: [UInt16: (Data, Double)] = [:]
  private var missing: [UInt16: DeskMiss] = [:]
  private var parityCache: [(seq: UInt16, plain: Data)?] = Array(repeating: nil, count: deskParityCacheSize)
  private var parityBlocks: [DeskParityBlock] = []
  private var gapsUs: [UInt32] = []
  private var delays: [Double] = []
  private var delayFloor: [(Int, Double)] = []

  private(set) var expect: UInt16 = 0
  private(set) var haveSeq = false
  private(set) var highest: UInt16 = 0
  private(set) var rtt: Double = 0.15
  private(set) var hasMeasuredRtt = false
  private(set) var lastEchoedMonoUs: UInt64 = 0
  private(set) var parityRecovered = 0
  private(set) var ltrRecoveries = 0
  private(set) var recoveries = 0
  private(set) var parityActive = false
  var lastGoodFrame: UInt64 = 0
  var needIDR = false
  private(set) var waitingKey = true
  var nextKeyNow = false
  private(set) var primed = false
  private(set) var lossInterval: UInt32 = 0
  private(set) var lossTotal: UInt32 = 0
  private(set) var packetsInterval: UInt32 = 0
  private(set) var inputAck = 0

  private var lastRefreshAsk: Double = 0
  private var fillFrame: UInt64?
  private var lastFrameAt: Double = 0

  var onFrameRollback: ((UInt64) -> Bool)?

  init(
    depacketizer: DeskDepacketizer,
    nack: Bool,
    sendPacket: @escaping (UInt8, Data) -> Void,
    deliverUnits: @escaping ([DeskAccessUnit], Double) -> Void,
    monoUsFn: @escaping () -> UInt64 = deskMonoUs,
    monoSecondsFn: @escaping () -> Double = deskMonoSeconds
  ) {
    self.depacketizer = depacketizer
    self.nack = nack
    self.sendPacket = sendPacket
    self.deliverUnits = deliverUnits
    self.monoUsFn = monoUsFn
    self.monoSecondsFn = monoSecondsFn
  }

  func reset() {
    depacketizer.reset()
    waitingKey = true
    nextKeyNow = false
    primed = false
    haveSeq = false
    expect = 0
    highest = 0
    held.removeAll()
    missing.removeAll()
    rtt = 0.15
    hasMeasuredRtt = false
    lastEchoedMonoUs = 0
    parityRecovered = 0
    ltrRecoveries = 0
    recoveries = 0
    parityActive = false
    parityCache = Array(repeating: nil, count: deskParityCacheSize)
    parityBlocks.removeAll(keepingCapacity: true)
    lastGoodFrame = 0
    lastRefreshAsk = 0
    needIDR = false
    fillFrame = nil
    lastFrameAt = 0
    lossInterval = 0
    lossTotal = 0
    packetsInterval = 0
    gapsUs.removeAll(keepingCapacity: true)
    delays.removeAll(keepingCapacity: true)
    delayFloor.removeAll(keepingCapacity: true)
  }

  func markDecoderBroken() {
    needIDR = true
    markLost()
  }

  func markLost() {
    if !waitingKey {
      waitingKey = true
      nextKeyNow = true
    }
  }

  private func cacheVideo(seq: UInt16, plain: Data) {
    parityCache[Int(seq & 0x1ff)] = (seq, plain)
  }

  private func cachedVideo(_ seq: UInt16) -> Data? {
    if let entry = parityCache[Int(seq & 0x1ff)], entry.seq == seq {
      return entry.plain
    }
    return nil
  }

  private func recordLoss(_ n: Int) {
    guard n > 0 else { return }
    let delta = UInt32(n)
    lossInterval += delta
    lossTotal += delta
  }

  private func countUncountedMissing() -> Int {
    var n = 0
    for m in missing.values where m.asked == 0 {
      n += 1
    }
    return n
  }

  /// 一个视频包按 RTP 序号排进来。跳过了几个先记入 missing：仅在真正发 NACK、奇偶还原、
  /// 跳帧/放弃或 !nack 时计入丢包，避免 UDP 轻度乱序误记丢包。
  /// 注：重传包与重复到达包仍按既有口径计入 packetsInterval。
  func receive(_ plain: Data, at arrival: Double, fromParity: Bool = false) {
    guard plain.count >= 29 else { return }
    let seq = beU16(plain, 19)
    if !fromParity {
      packetsInterval += 1
    }
    if !haveSeq {
      expect = seq
      highest = seq
      haveSeq = true
    }
    let ahead = seq &- expect
    if ahead >= 32768 { return }
    cacheVideo(seq: seq, plain: plain)
    var filled = fromParity
    let miss = missing.removeValue(forKey: seq)
    if let miss {
      filled = true
      if fromParity && miss.asked == 0 {
        // 奇偶 0-RTT 还原在首轮 NACK 之前救回，补记真实丢包 1 次
        recordLoss(1)
      }
      if !fromParity, !hasMeasuredRtt, miss.asked > 0 {
        rtt = rtt * 0.8 + max(arrival - miss.firstAsk, 0.005) * 0.2
      }
    } else if ahead > 0, held[seq] != nil {
      return
    }
    var addedMissing = false
    var immediateNack = false
    var burstMiss = false
    let far = Int(Int16(bitPattern: highest &- expect))
    if fromParity && miss == nil && Int(ahead) > far {
      // 块尾包丢失且奇偶包先于后续包/Tail 到达，missing 尚未建表，显式补记 1 次丢包
      recordLoss(1)
    }
    if Int(ahead) > far {
      let gap = Int(ahead) - far - 1
      if nack, gap > 0, gap <= deskNackWindow {
        // 单包缺口给予微宽限（奇偶激活 2ms / 纯乱序 3ms），规避 5G/Wi-Fi 轻度乱序误发 NACK 与误记丢包
        let useGrace = gap == 1
        let grace: Double
        if !useGrace {
          grace = 0
        } else if parityActive {
          grace = arrival + deskParityGrace
        } else {
          grace = arrival + deskReorderGrace
        }
        var s = highest &+ 1
        while s != seq {
          if missing[s] == nil && held[s] == nil {
            missing[s] = DeskMiss(found: arrival, graceUntil: grace)
            addedMissing = true
          }
          s = s &+ 1
        }
        if !useGrace {
          immediateNack = true
        }
        if gap >= 3 {
          burstMiss = true
        }
      } else if gap > 0 {
        recordLoss(countUncountedMissing() + gap)
        held.removeAll()
        missing.removeAll()
        depacketizer.clearFrame()
        expect = seq
        highest = seq
        markLost()
        var ready: [DeskAccessUnit] = []
        collectUnit(plain, at: arrival, filled: false, into: &ready)
        if !ready.isEmpty { deliverUnits(ready, arrival) }
        return
      }
      highest = seq
    }
    if seq == expect {
      var ready: [DeskAccessUnit] = []
      collectUnit(plain, at: arrival, filled: filled, into: &ready)
      drain(into: &ready)
      if !ready.isEmpty { deliverUnits(ready, arrival) }
    } else {
      held[seq] = (plain, arrival)
    }
    if addedMissing, !missing.isEmpty {
      let nearMissing = missing.keys.filter { ($0 &- expect) < 12 }
      if nearMissing.count >= 2 {
        for s in nearMissing {
          missing[s]?.graceUntil = 0
        }
        immediateNack = true
      }
      if burstMiss {
        maybeRequestRefresh(arrival)
      }
    }
    if !fromParity, !parityBlocks.isEmpty {
      tryResolveParity(at: arrival)
    }
    let recoveryPkt = (plain[plain.startIndex] & 0x05) != 0
    if immediateNack || (recoveryPkt && missing[expect] != nil) {
      serviceMissing(arrival)
    }
  }

  func noteParity(_ plain: Data, at now: Double) {
    guard let block = deskParseParityBlock(plain) else { return }
    parityActive = true
    parityBlocks.append(block)
    if parityBlocks.count > deskParityBlockCap {
      parityBlocks.removeFirst(parityBlocks.count - deskParityBlockCap)
    }
    tryResolveParity(at: now)
    if parityBlocks.contains(where: { $0.baseSeq == block.baseSeq && $0.count == block.count }) {
      var cleared = false
      var missingInBlock = 0
      for i in 0 ..< block.count {
        let s = block.baseSeq &+ UInt16(i)
        if let m = missing[s] {
          missingInBlock += 1
          if m.graceUntil > 0 {
            missing[s]?.graceUntil = 0
            cleared = true
          }
        }
      }
      if missingInBlock >= 3 {
        maybeRequestRefresh(now)
      }
      if cleared || missingInBlock >= 2 {
        serviceMissing(now)
      }
    }
  }

  private func tryResolveParity(at arrival: Double) {
    guard haveSeq, !parityBlocks.isEmpty else { return }
    var progress = true
    while progress {
      progress = false
      var kept: [DeskParityBlock] = []
      var recovered: [Data] = []
      for block in parityBlocks {
        let lastSeq = block.baseSeq &+ UInt16(block.count - 1)
        if (lastSeq &- expect) >= 32768 { continue }
        var missSeq: UInt16 = 0
        var missCount = 0
        for i in 0 ..< block.count {
          let s = block.baseSeq &+ UInt16(i)
          if cachedVideo(s) == nil {
            missSeq = s
            missCount += 1
          }
        }
        if missCount == 0 { continue }
        if missCount > 1 {
          kept.append(block)
          continue
        }
        if (missSeq &- expect) >= 32768 { continue }
        var lenXor = block.lenXor
        for i in 0 ..< block.count {
          let s = block.baseSeq &+ UInt16(i)
          if s == missSeq { continue }
          if let p = cachedVideo(s) {
            lenXor ^= p.count
          }
        }
        let recLen = lenXor & 0xffff
        guard recLen >= 29, recLen <= block.bodyXor.count else { continue }
        var bytes = [UInt8](block.bodyXor.prefix(recLen))
        for i in 0 ..< block.count {
          let s = block.baseSeq &+ UInt16(i)
          if s == missSeq { continue }
          if let p = cachedVideo(s) {
            let n = min(p.count, recLen)
            p.withUnsafeBytes { raw in
              guard let base = raw.baseAddress?.assumingMemoryBound(to: UInt8.self) else { return }
              for j in 0 ..< n { bytes[j] ^= base[j] }
            }
          }
        }
        let recPlain = Data(bytes)
        guard beU16(recPlain, 19) == missSeq else { continue }
        recovered.append(recPlain)
      }
      parityBlocks = kept
      for recPlain in recovered {
        parityRecovered += 1
        progress = true
        receive(recPlain, at: arrival, fromParity: true)
      }
    }
  }

  func noteTail(_ plain: Data, at now: Double) {
    guard plain.count >= 2, haveSeq else { return }
    let lastSeq = beU16(plain, 0)
    let ahead = lastSeq &- expect
    guard ahead < 32768 else { return }
    let far = Int(Int16(bitPattern: highest &- expect))
    let gap = Int(ahead) - far
    guard gap > 0 else { return }
    if nack, gap <= deskNackWindow {
      var s = highest &+ 1
      for _ in 0 ..< gap {
        if missing[s] == nil && held[s] == nil {
          missing[s] = DeskMiss(found: now, graceUntil: 0)
        }
        s = s &+ 1
      }
      highest = lastSeq
      if gap >= 3 {
        maybeRequestRefresh(now)
      }
      // 由 serviceMissing 在首轮 NACK 时统一记账，避免与 noteTail 重复累加
      serviceMissing(now)
    } else {
      recordLoss(countUncountedMissing() + gap)
      held.removeAll()
      missing.removeAll()
      depacketizer.clearFrame()
      expect = lastSeq &+ 1
      highest = lastSeq
      markLost()
    }
  }

  private func drain(into ready: inout [DeskAccessUnit]) {
    while let (plain, at) = held.removeValue(forKey: expect) {
      collectUnit(plain, at: at, filled: false, into: &ready)
    }
  }

  private func maybeRequestRefresh(_ now: Double) {
    guard primed, now - lastRefreshAsk >= deskRefreshGap else { return }
    lastRefreshAsk = now
    let rttMs = Int((rtt * 1000.0).rounded())
    sendPacket(deskKindKeyframe, deskEncodeRefreshKeyframe(rttMs: rttMs))
  }

  private func findCompleteRecoveryInHeld() -> (startSeq: UInt16, isLTR: Bool)? {
    guard !held.isEmpty else { return nil }
    let ordered = held.keys.sorted { ($0 &- expect) < ($1 &- expect) }
    var seenFrames = Set<UInt64>()
    var best: (startSeq: UInt16, isLTR: Bool)?
    for seq in ordered {
      guard let (plain, _) = held[seq] else { continue }
      let frameNum = beU64(plain, 1)
      if seenFrames.contains(frameNum) { continue }
      seenFrames.insert(frameNum)
      let b = plain.startIndex
      let isKey = (plain[b] & 0x01) != 0
      let isRecovery = (plain[b] & 0x04) != 0
      guard isKey || (primed && !needIDR && isRecovery) else { continue }
      if (plain[b] & 0x08) == 0 {
        if let prev = cachedVideo(seq &- 1) {
          if beU64(prev, 1) == frameNum { continue }
        } else if plain.count >= 32 {
          let fuType = (plain[b + 29] >> 1) & 0x3f
          if fuType == 49 && (plain[b + 31] & 0x80) == 0 { continue }
        }
      }
      var cur = seq
      var complete = false
      while let (p, _) = held[cur], beU64(p, 1) == frameNum {
        if (p[p.startIndex + 18] & 0x80) != 0 {
          complete = true
          break
        }
        cur = cur &+ 1
      }
      if complete {
        best = (seq, isRecovery && !isKey)
      }
    }
    return best
  }

  private func skipToRecovery(_ recoveryStartSeq: UInt16, isLTR: Bool, at now: Double) {
    var s = expect
    while s != recoveryStartSeq {
      if let m = missing.removeValue(forKey: s), m.asked == 0 {
        recordLoss(1)
      }
      held.removeValue(forKey: s)
      s = s &+ 1
    }
    depacketizer.clearFrame()
    expect = recoveryStartSeq
    if !waitingKey {
      if isLTR {
        ltrRecoveries += 1
      } else {
        recoveries += 1
      }
    }
    var ready: [DeskAccessUnit] = []
    drain(into: &ready)
    if !ready.isEmpty { deliverUnits(ready, now) }
  }

  func serviceMissing(_ now: Double) {
    guard nack, !missing.isEmpty else { return }
    let retry = min(max(rtt * 1.15 + 0.005, 0.012), 0.25)
    var ask: [UInt16] = []
    for (seq, miss) in missing where miss.asked < 4 {
      let ready: Bool
      if miss.asked == 0 {
        ready = now >= miss.graceUntil
      } else if miss.asked == 1 {
        ready = now - miss.lastAsk >= deskBackupNackDelay
      } else {
        ready = now - miss.lastAsk >= retry
      }
      if ready {
        ask.append(seq)
        missing[seq]!.lastAsk = now
        if miss.asked == 0 {
          missing[seq]!.firstAsk = now
          recordLoss(1)
        }
        missing[seq]!.asked += 1
      }
    }
    if ask.count > 1 {
      ask.sort { ($0 &- expect) < ($1 &- expect) }
    }
    var start = 0
    while start < ask.count {
      let end = min(start + deskNackMax, ask.count)
      sendPacket(deskKindNack, deskEncodeNack(ask, start: start, end: end))
      start = end
    }
    guard let first = missing[expect] else { return }
    let preAsk = max(rtt * 1.15, 0.025)
    if now - first.found >= preAsk {
      maybeRequestRefresh(now)
    }
    let shortGiveUp = min(max(rtt * 1.6, 0.042), 0.12)
    let ltrSkipWait = min(max(rtt * 0.75, 0.015), shortGiveUp)
    let wait = now - first.found
    if let rec = findCompleteRecoveryInHeld() {
      let canSkip = rec.isLTR ? (wait >= ltrSkipWait) : (wait >= shortGiveUp)
      if canSkip {
        skipToRecovery(rec.startSeq, isLTR: rec.isLTR, at: now)
        return
      }
    }
    let giveUp = min(max(rtt * 3 + 0.1, 0.25), 1.0)
    guard now - first.found > giveUp || held.count > 2048 else { return }
    guard let resume = held.keys.min(by: { ($0 &- expect) < ($1 &- expect) }) else {
      recordLoss(countUncountedMissing())
      missing.removeAll()
      expect = highest &+ 1
      markLost()
      return
    }
    var s = expect
    while s != resume {
      if let m = missing.removeValue(forKey: s), m.asked == 0 {
        recordLoss(1)
      }
      s = s &+ 1
    }
    depacketizer.clearFrame()
    expect = resume
    markLost()
    var ready: [DeskAccessUnit] = []
    drain(into: &ready)
    if !ready.isEmpty { deliverUnits(ready, now) }
  }

  private func collectUnit(
    _ plain: Data, at arrival: Double, filled: Bool, into ready: inout [DeskAccessUnit]
  ) {
    expect = plain.count >= 21 ? beU16(plain, 19) &+ 1 : expect &+ 1
    let number = beU64(plain, 1)
    if filled { fillFrame = number }
    guard let unit = depacketizer.push(plain) else { return }
    let idr = unit.nals.contains { (16 ... 21).contains(nalType($0)) }
    if waitingKey {
      if unit.key || idr || (primed && !needIDR && unit.recovery) {
        if primed {
          if unit.recovery && !unit.key && !idr {
            ltrRecoveries += 1
          } else {
            recoveries += 1
          }
        }
        if unit.key || idr {
          needIDR = false
        }
        waitingKey = false
        primed = true
      } else {
        return
      }
    } else if unit.key || idr {
      needIDR = false
    }
    if unit.key || idr {
      let rolledBack = onFrameRollback?(unit.frame) ?? (unit.frame <= lastGoodFrame)
      if rolledBack {
        lastGoodFrame = 0
      }
    }
    if fillFrame == unit.frame {
      lastFrameAt = 0
    } else {
      if lastFrameAt != 0 {
        gapsUs.append(UInt32(min(max(arrival - lastFrameAt, 0) * 1_000_000, Double(UInt32.max))))
      }
      lastFrameAt = max(arrival, lastFrameAt)
      noteDelay(capture: beU64(plain, 9))
    }
    ready.append(unit)
  }

  func buildAndSendReport(syncAckFrame: () -> Void = {}) {
    let loss = lossInterval
    let packets = packetsInterval
    let high = UInt64(expect)
    let gap = medianGap()
    let queue = queueDelayUs()
    lossInterval = 0
    packetsInterval = 0
    gapsUs.removeAll(keepingCapacity: true)
    delays.removeAll(keepingCapacity: true)
    syncAckFrame()
    let raw = deskEncodeReport(
      highest: high,
      loss: loss,
      packets: packets,
      queueUs: queue,
      gapUs: gap,
      monoUs: monoUsFn(),
      ackFrame: lastGoodFrame
    )
    sendPacket(deskKindReport, raw)
  }

  /// 单调时钟与 Mac 采集时刻做差，常数钟差在 median - floor 时自动抵消；手机 NTP 校时不再污染延迟基线。
  private func noteDelay(capture: UInt64) {
    guard capture > 0 else { return }
    let mono = monoSecondsFn()
    let delay = mono - Double(capture) / 1e9
    delays.append(delay)
    let second = Int(floor(mono))
    if let last = delayFloor.last, last.0 == second {
      delayFloor[delayFloor.count - 1].1 = min(last.1, delay)
    } else {
      delayFloor.append((second, delay))
    }
    delayFloor.removeAll { $0.0 < second - 10 }
  }

  private func queueDelayUs() -> UInt64? {
    guard !delays.isEmpty, let floor = delayFloor.map({ $0.1 }).min() else { return nil }
    let sorted = delays.sorted()
    let queue = max(0, sorted[sorted.count / 2] - floor)
    return UInt64(min(queue * 1_000_000, Double(UInt32.max)))
  }

  func noteBeat(_ plain: Data) {
    guard let beat = deskDecodeBeat(plain) else { return }
    inputAck = Int(beat.inputAck)
    if let echoMonoUs = beat.echoMonoUs, let holdUs = beat.holdUs {
      let nowMonoUs = monoUsFn()
      if echoMonoUs > lastEchoedMonoUs, echoMonoUs <= UInt64.max - holdUs, nowMonoUs > echoMonoUs + holdUs {
        lastEchoedMonoUs = echoMonoUs
        let sample = min(max(Double(nowMonoUs - echoMonoUs - holdUs) / 1_000_000.0, 0.002), 10.0)
        if !hasMeasuredRtt {
          rtt = sample
          hasMeasuredRtt = true
        } else {
          rtt = rtt * 0.75 + sample * 0.25
        }
      }
    }
  }

  private func medianGap() -> UInt32 {
    guard !gapsUs.isEmpty else { return 0 }
    let sorted = gapsUs.sorted()
    return sorted[sorted.count / 2]
  }
}
