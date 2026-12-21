import CryptoKit
import Foundation

// macOS CLI 黄金样本校验入口（不属于 Xcode Runner target，由 mobile/ios/scripts/desk-golden.sh 编译运行）。

func fail(_ msg: String) -> Never {
  fputs("FAIL: \(msg)\n", stderr)
  exit(1)
}

func check(_ cond: Bool, _ msg: @autoclosure () -> String) {
  if !cond { fail(msg()) }
}

func hexData(_ s: String) -> Data {
  if s.isEmpty { return Data() }
  var out = Data(capacity: s.count / 2)
  var idx = s.startIndex
  while idx < s.endIndex {
    let next = s.index(idx, offsetBy: 2)
    guard let b = UInt8(s[idx ..< next], radix: 16) else { fail("bad hex: \(s)") }
    out.append(b)
    idx = next
  }
  return out
}

func toHex(_ d: Data) -> String {
  d.map { String(format: "%02x", $0) }.joined()
}

func u64Hex(_ s: String) -> UInt64 {
  let d = hexData(s)
  check(d.count == 8, "u64 hex length != 8")
  return beU64(d, 0)
}

func symmetricKeyData(_ key: SymmetricKey) -> Data {
  key.withUnsafeBytes { Data($0) }
}

@main
struct DeskGoldenMain {
  static func main() {
    guard CommandLine.arguments.count >= 2 else {
      fail("usage: desk_golden <path/to/golden_vectors.json>")
    }
let path = CommandLine.arguments[1]
guard let raw = try? Data(contentsOf: URL(fileURLWithPath: path)),
  let root = try? JSONSerialization.jsonObject(with: raw) as? [String: Any]
else {
  fail("cannot load json from \(path)")
}

// 1. HKDF 64B IKM
do {
  let sec = root["hkdf_keys"] as! [String: Any]
  let sendKey = hexData(sec["mac_send_key"] as! String)
  let recvKey = hexData(sec["mac_recv_key"] as! String)
  let nonce = hexData(sec["nonce"] as! String)
  var secret = Data()
  secret.append(sendKey)
  secret.append(recvKey)
  let keys = DeskKeys.derive(secret: secret, nonce: nonce)
  check(toHex(symmetricKeyData(keys.toMobile)) == (sec["to_mobile"] as! String), "hkdf to_mobile mismatch")
  check(toHex(symmetricKeyData(keys.toMac)) == (sec["to_mac"] as! String), "hkdf to_mac mismatch")
}

// 2. AEAD packets
do {
  let sec = root["aead_packets"] as! [String: Any]
  let keyMobile = SymmetricKey(data: hexData(sec["to_mobile_key"] as! String))
  let keyMac = SymmetricKey(data: hexData(sec["to_mac_key"] as! String))

  for rawCase in sec["valid"] as! [[String: Any]] {
    let name = rawCase["name"] as! String
    let dir = UInt8(rawCase["dir"] as! Int)
    let kind = UInt8(rawCase["kind"] as! Int)
    let counter = u64Hex(rawCase["counter_hex"] as! String)
    let plain = hexData(rawCase["plain"] as! String)
    let wantPacket = hexData(rawCase["packet"] as! String)
    let key = dir == deskDirToMobile ? keyMobile : keyMac

    let sealed = try! deskSeal(key, dir, kind, counter, plain)
    check(sealed == wantPacket, "aead seal mismatch for \(name)")

    guard let opened = deskOpen(key, dir, wantPacket) else {
      fail("aead open failed for \(name)")
    }
    check(opened.0 == kind && opened.1 == counter && opened.2 == plain, "aead open mismatch for \(name)")
  }

  for rawCase in sec["invalid"] as! [[String: Any]] {
    let name = rawCase["name"] as! String
    let dir = UInt8(rawCase["dir"] as! Int)
    let packet = hexData(rawCase["packet"] as! String)
    let key = dir == deskDirToMobile ? keyMobile : keyMac
    check(deskOpen(key, dir, packet) == nil, "aead invalid \(name) must be rejected")
  }
}

// 3. HEVC depacketizer + Data slice (startIndex != 0) safety
do {
  let sec = root["video_packetize"] as! [String: Any]
  for rawCase in sec["hevc"] as! [[String: Any]] {
    let name = rawCase["name"] as! String
    let pkts = rawCase["packets"] as! [String]
    let dep = HevcDepacketizer()
    var unit: DeskAccessUnit?
    for (idx, pktHex) in pkts.enumerated() {
      // 故意构造非零 startIndex 的 Data 切片，验证 beU16/beU64/HevcDepacketizer 无偏移错读
      let rawPkt = hexData(pktHex)
      var padded = Data([0xaa, 0xbb, 0xcc, 0xdd])
      padded.append(rawPkt)
      let slice = padded[4 ..< (4 + rawPkt.count)]
      let res = dep.push(slice)
      if idx < pkts.count - 1 {
        check(res == nil, "\(name) intermediate pkt \(idx) emitted")
      } else {
        unit = res
      }
    }
    guard let u = unit else { fail("\(name) did not emit unit") }
    check(u.frame == UInt64((rawCase["frame_number"] as! NSNumber).uint64Value), "\(name) frame mismatch")
    check(u.capture == Int64(rawCase["capture_unix_nano"] as! String)!, "\(name) capture mismatch")
    check(u.key == (rawCase["keyframe"] as! Bool), "\(name) keyframe mismatch")
    check(u.ltr == (rawCase["ltr"] as! Bool), "\(name) ltr mismatch")
    check(u.recovery == (rawCase["recovery"] as! Bool), "\(name) recovery mismatch")
    let wantNals = (rawCase["expected_nals"] as! [String]).map(hexData)
    check(u.nals == wantNals, "\(name) nals mismatch")
  }

  for rawCase in sec["hevc_invalid"] as! [[String: Any]] {
    let name = rawCase["name"] as! String
    let dep = HevcDepacketizer()
    for pktHex in rawCase["packets"] as! [String] {
      check(dep.push(hexData(pktHex)) == nil, "hevc_invalid \(name) should not emit")
    }
  }
}

// 4. Parity FEC
do {
  let sec = root["parity_fec"] as! [String: Any]
  let pkts = (sec["video_packets"] as! [String]).map(hexData)
  let parityPlain = hexData(sec["parity_plain"] as! String)
  let drops = sec["drop_indices"] as! [Int]

  guard let parsed = deskParseParityBlock(parityPlain) else {
    fail("deskParseParityBlock failed")
  }
  check(parsed.baseSeq == UInt16(sec["base_seq"] as! Int), "parity base_seq mismatch")
  check(parsed.count == pkts.count, "parity count mismatch")

  let primePkt = hexData(sec["prime_packet"] as! String)
  for drop in drops {
    var delivered: [UInt64] = []
    let core = DeskReceiverCore(
      depacketizer: HevcDepacketizer(),
      nack: true,
      sendPacket: { _, _ in },
      deliverUnits: { units, _ in
        for u in units { delivered.append(u.frame) }
      },
      monoUsFn: { 1_000_000 },
      monoSecondsFn: { 100.0 }
    )
    core.receive(primePkt, at: 0.999)
    for (idx, pkt) in pkts.enumerated() where idx != drop {
      core.receive(pkt, at: 1.0 + Double(idx) * 0.001)
    }
    core.noteParity(parityPlain, at: 1.010)
    check(core.parityRecovered == 1, "parity drop=\(drop) did not recover")
    check(delivered == [99, 100, 101, 102, 103], "parity drop=\(drop) delivered=\(delivered)")
  }
}

// 5. Control packets
do {
  let sec = root["control_packets"] as! [String: Any]
  for rawCase in sec["reports"] as! [[String: Any]] {
    let name = rawCase["name"] as! String
    let hasQueue = rawCase["has_queue"] as! Bool
    let encoded = deskEncodeReport(
      highest: (rawCase["highest"] as! NSNumber).uint64Value,
      loss: (rawCase["loss"] as! NSNumber).uint32Value,
      packets: (rawCase["packets"] as! NSNumber).uint32Value,
      queueUs: hasQueue ? (rawCase["queue_us"] as! NSNumber).uint64Value : nil,
      gapUs: (rawCase["gap_us"] as! NSNumber).uint32Value,
      monoUs: UInt64(rawCase["mono_us"] as! String)!,
      ackFrame: (rawCase["ack_frame"] as! NSNumber).uint64Value
    )
    check(encoded == hexData(rawCase["plain"] as! String), "report \(name) mismatch")
  }

  for rawCase in sec["beats"] as! [[String: Any]] {
    let name = rawCase["name"] as! String
    guard let beat = deskDecodeBeat(hexData(rawCase["plain"] as! String)) else {
      fail("beat decode failed \(name)")
    }
    check(beat.timestamp == UInt64(rawCase["timestamp"] as! String)!, "beat ts \(name)")
    check(beat.inputAck == (rawCase["input_ack"] as! NSNumber).uint64Value, "beat ack \(name)")
    if rawCase["has_echo"] as! Bool {
      check(beat.echoMonoUs == UInt64(rawCase["echo_mono_us"] as! String)!, "beat echo \(name)")
      check(beat.holdUs == (rawCase["hold_us"] as! NSNumber).uint64Value, "beat hold \(name)")
    } else {
      check(beat.echoMonoUs == nil && beat.holdUs == nil, "beat legacy echo \(name)")
    }
  }

  let nack = sec["nack"] as! [String: Any]
  let seqs = (nack["seqs"] as! [Int]).map { UInt16($0) }
  check(deskEncodeNack(seqs) == hexData(nack["plain"] as! String), "nack mismatch")

  let refresh = sec["keyframe_refresh"] as! [String: Any]
  check(
    deskEncodeRefreshKeyframe(rttMs: refresh["rtt_ms"] as! Int) == hexData(refresh["plain"] as! String),
    "keyframe refresh mismatch"
  )
}

// 6. Relay HRY1
do {
  let sec = root["relay_hry1"] as! [String: Any]
  let token = hexData(sec["token"] as! String)
  check(deskRelayRegister(token: token) == hexData(sec["register_phone"] as! String), "relay register mismatch")
  check(deskRelayProbe() == hexData(sec["probe"] as! String), "relay probe mismatch")
  check(deskRelayPunch() == hexData(sec["punch"] as! String), "relay punch mismatch")

  let v4 = sec["probe_reply_v4"] as! [String: Any]
  check(deskParseRelayProbeReply(hexData(v4["packet"] as! String)) == (v4["addr"] as! String), "relay v4 mismatch")
  let v6 = sec["probe_reply_v6"] as! [String: Any]
  check(deskParseRelayProbeReply(hexData(v6["packet"] as! String)) == (v6["addr"] as! String), "relay v6 mismatch")
  for (i, badHex) in (sec["probe_reply_invalid"] as! [String]).enumerated() {
    check(deskParseRelayProbeReply(hexData(badHex)) == nil, "relay invalid[\(i)] accepted")
  }
}

// 7. Replay window
do {
  let steps = root["replay_window"] as! [[String: Any]]
  let replay = DeskReplay()
  for (i, step) in steps.enumerated() {
    let n = u64Hex(step["counter_hex"] as! String)
    let want = step["accept"] as! Bool
    check(replay.accept(n) == want, "replay[\(i)] mismatch")
  }
}

// 8. Receiver traces
do {
  let traces = root["receiver_trace"] as! [[String: Any]]
  for tc in traces {
    let name = tc["name"] as! String
    var delivered: [UInt64] = []
    var nackCount = 0
    var refreshCount = 0
    var curMonoUs: UInt64 = 1_000_000
    var curMonoSec: Double = 100.0
    let core = DeskReceiverCore(
      depacketizer: HevcDepacketizer(),
      nack: tc["nack"] as! Bool,
      sendPacket: { kind, plain in
        if kind == deskKindNack { nackCount += 1 }
        if kind == deskKindKeyframe, !plain.isEmpty, plain[plain.startIndex] == 1 { refreshCount += 1 }
      },
      deliverUnits: { units, _ in
        for u in units { delivered.append(u.frame) }
      },
      monoUsFn: { curMonoUs },
      monoSecondsFn: { curMonoSec }
    )
    for st in tc["steps"] as! [[String: Any]] {
      let t = (st["t"] as! NSNumber).doubleValue
      curMonoSec = t
      if let m = st["mono_us"] as? String, !m.isEmpty, let v = UInt64(m) {
        curMonoUs = v
      }
      switch st["op"] as! String {
      case "video": core.receive(hexData(st["plain"] as! String), at: t)
      case "parity": core.noteParity(hexData(st["plain"] as! String), at: t)
      case "tail": core.noteTail(hexData(st["plain"] as! String), at: t)
      case "service": core.serviceMissing(t)
      case "beat": core.noteBeat(hexData(st["plain"] as! String))
      case "report": core.buildAndSendReport()
      default: fail("unknown trace op")
      }
    }
    let exp = tc["expect"] as! [String: Any]
    let wantFrames = (exp["delivered_frames"] as! [NSNumber]).map { $0.uint64Value }
    check(delivered == wantFrames, "\(name) delivered_frames: got \(delivered), want \(wantFrames)")
    check(Int(core.lossTotal) == (exp["loss_total"] as! Int), "\(name) loss_total: got \(core.lossTotal)")
    check(core.parityRecovered == (exp["parity_recovered"] as! Int), "\(name) parity_recovered")
    check(core.recoveries == (exp["recoveries"] as! Int), "\(name) recoveries")
    check(core.ltrRecoveries == (exp["ltr_recoveries"] as! Int), "\(name) ltr_recoveries")
    check(nackCount == (exp["nack_count"] as! Int), "\(name) nack_count: got \(nackCount)")
    check(refreshCount == (exp["refresh_count"] as! Int), "\(name) refresh_count: got \(refreshCount)")
  }
}

    // 9. Monotonic queue delay (independent of wall clock)
    do {
      var reports: [Data] = []
      var monoSec: Double = 50.0
      let core = DeskReceiverCore(
        depacketizer: HevcDepacketizer(),
        nack: true,
        sendPacket: { kind, plain in
          if kind == deskKindReport { reports.append(plain) }
        },
        deliverUnits: { _, _ in },
        monoUsFn: { UInt64(monoSec * 1_000_000.0) },
        monoSecondsFn: { monoSec }
      )
      let prime = hexData((root["parity_fec"] as! [String: Any])["prime_packet"] as! String)
      let baseCapture = beU64(prime, 9)
      func makeFramePkt(frame: UInt64, seq: UInt16, captureNs: UInt64) -> Data {
        var pkt = prime
        pkt[0] = frame == 1 ? 0x09 : 0x08
        var f = frame.bigEndian
        withUnsafeBytes(of: &f) { pkt.replaceSubrange(1 ..< 9, with: $0) }
        var c = captureNs.bigEndian
        withUnsafeBytes(of: &c) { pkt.replaceSubrange(9 ..< 17, with: $0) }
        pkt[19] = UInt8(seq >> 8)
        pkt[20] = UInt8(seq & 0xff)
        return pkt
      }
      for i in 0 ..< 3 {
        monoSec = 50.0 + Double(i) * 0.016
        core.receive(makeFramePkt(frame: UInt64(1 + i), seq: UInt16(10 + i), captureNs: baseCapture + UInt64(i) * 16_000_000), at: monoSec)
      }
      core.buildAndSendReport()
      for i in 3 ..< 6 {
        monoSec = 50.0 + Double(i) * 0.016 + 0.025
        core.receive(makeFramePkt(frame: UInt64(1 + i), seq: UInt16(10 + i), captureNs: baseCapture + UInt64(i) * 16_000_000), at: monoSec)
      }
      core.buildAndSendReport()
      check(reports.count == 2, "expected 2 reports")
      let q0 = beU64(reports[0], 16)
      let flag0 = beU64(reports[0], 24)
      let q1 = beU64(reports[1], 16)
      let flag1 = beU64(reports[1], 24)
      check(flag0 == 1 && flag1 == 1, "report queue flag mismatch")
      check(q0 < 50, "baseline queue should be ~0us, got \(q0)")
      check(q1 >= 24_900 && q1 <= 25_100, "queued report should be ~25000us, got \(q1)")
    }

    print("PASS: Swift desk golden vectors (all 8 groups)")
  }
}
