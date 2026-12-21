import CryptoKit
import Darwin
import Foundation

// 远程桌面纯协议内核（仅依赖 Foundation/CryptoKit/Darwin，零 UIKit/VideoToolbox 依赖，
// 供 DeskSession 与 macOS CLI Golden Vectors 单测共用）。

let deskPacketLimit = 1200
let deskDirToMac: UInt8 = 0
let deskDirToMobile: UInt8 = 1
let deskKindHello: UInt8 = 1
let deskKindVideo: UInt8 = 2
let deskKindReport: UInt8 = 3
let deskKindInput: UInt8 = 4
let deskKindKeyframe: UInt8 = 5
let deskKindBeat: UInt8 = 6
let deskKindNack: UInt8 = 7
let deskKindTail: UInt8 = 8
let deskKindParity: UInt8 = 9
/// 一个补发请求最多点这么多个序号（u16），远小于包长上限
let deskNackMax = 64
/// 一次缺这么多以上不点名补发，当成断档直接要关键帧
let deskNackWindow = 512
let deskParityCacheSize = 512
let deskParityBlockCap = 32
let deskParityGrace: Double = 0.002
let deskReorderGrace: Double = 0.003
let deskBackupNackDelay: Double = 0.003
let deskRefreshGap: Double = 0.035
let deskRelayTokenLen = 16

enum DeskCodec: String {
  case hevc
  case h264
}

enum DeskError: Error {
  case badAddress
  case socket
  case unsupportedCodec
}

struct DeskKeys {
  let toMobile: SymmetricKey
  let toMac: SymmetricKey

  /// 和 internal/desk 的 HKDF 一致：info 是 posse-desk/v1，前 32 字节给手机收，后 32 字节给手机发。
  static func derive(secret: Data, nonce: Data) -> DeskKeys {
    let out = HKDF<SHA256>.deriveKey(
      inputKeyMaterial: SymmetricKey(data: secret),
      salt: nonce,
      info: Data("posse-desk/v1".utf8),
      outputByteCount: 64
    )
    let raw = out.withUnsafeBytes { Data($0) }
    return DeskKeys(
      toMobile: SymmetricKey(data: raw.prefix(32)),
      toMac: SymmetricKey(data: raw.suffix(32))
    )
  }
}

func deskNonce(_ dir: UInt8, _ counter: UInt64) -> AES.GCM.Nonce {
  var raw = Data(count: 12)
  raw[0] = dir
  var n = counter.bigEndian
  withUnsafeBytes(of: &n) { raw.replaceSubrange(4 ..< 12, with: $0) }
  return try! AES.GCM.Nonce(data: raw)
}

func deskSeal(
  _ key: SymmetricKey, _ dir: UInt8, _ kind: UInt8, _ counter: UInt64, _ plain: Data
) throws -> Data {
  guard 1 + 8 + plain.count + 16 <= deskPacketLimit else {
    throw DeskError.socket
  }
  var packet = Data([kind])
  var n = counter.bigEndian
  withUnsafeBytes(of: &n) { packet.append(contentsOf: $0) }
  let box = try AES.GCM.seal(
    plain, using: key, nonce: deskNonce(dir, counter), authenticating: Data([kind])
  )
  packet.append(box.ciphertext)
  packet.append(box.tag)
  return packet
}

/// 直接切接收缓冲。密文和 tag 不拷贝；明文是 open 新分配的，调用返回后缓冲可以复用。
func deskOpen(
  _ key: SymmetricKey, _ dir: UInt8, _ packet: UnsafeRawBufferPointer
) -> (UInt8, UInt64, Data)? {
  let count = packet.count
  guard count >= 1 + 8 + 16, count <= deskPacketLimit, let base = packet.baseAddress else {
    return nil
  }
  let kind = base.load(as: UInt8.self)
  var counterBits: UInt64 = 0
  withUnsafeMutableBytes(of: &counterBits) { dst in
    dst.copyMemory(from: UnsafeRawBufferPointer(start: base.advanced(by: 1), count: 8))
  }
  let counter = UInt64(bigEndian: counterBits)
  let cipherCount = count - 9 - 16
  let cipher = cipherCount == 0
    ? Data()
    : Data(
      bytesNoCopy: UnsafeMutableRawPointer(mutating: base.advanced(by: 9)),
      count: cipherCount,
      deallocator: .none
    )
  let tag = Data(
    bytesNoCopy: UnsafeMutableRawPointer(mutating: base.advanced(by: count - 16)),
    count: 16,
    deallocator: .none
  )
  guard
    let box = try? AES.GCM.SealedBox(nonce: deskNonce(dir, counter), ciphertext: cipher, tag: tag),
    let plain = try? AES.GCM.open(box, using: key, authenticating: Data([kind]))
  else { return nil }
  return (kind, counter, plain)
}

func deskOpen(_ key: SymmetricKey, _ dir: UInt8, _ data: Data) -> (UInt8, UInt64, Data)? {
  data.withUnsafeBytes { raw in
    deskOpen(key, dir, raw)
  }
}

/// 按相对 data.startIndex 的偏移读取大端无符号整数，兼容 Data 切片（startIndex != 0）。
func beU16(_ data: Data, _ offset: Int) -> UInt16 {
  let base = data.startIndex + offset
  var value: UInt16 = 0
  _ = withUnsafeMutableBytes(of: &value) { data.copyBytes(to: $0, from: base ..< base + 2) }
  return UInt16(bigEndian: value)
}

func beU32(_ data: Data, _ offset: Int) -> UInt32 {
  let base = data.startIndex + offset
  var value: UInt32 = 0
  _ = withUnsafeMutableBytes(of: &value) { data.copyBytes(to: $0, from: base ..< base + 4) }
  return UInt32(bigEndian: value)
}

func beU64(_ data: Data, _ offset: Int) -> UInt64 {
  let base = data.startIndex + offset
  var value: UInt64 = 0
  _ = withUnsafeMutableBytes(of: &value) { data.copyBytes(to: $0, from: base ..< base + 8) }
  return UInt64(bigEndian: value)
}

func deskMonoUs() -> UInt64 {
  DispatchTime.now().uptimeNanoseconds / 1000
}

func deskMonoSeconds() -> Double {
  Double(DispatchTime.now().uptimeNanoseconds) / 1_000_000_000.0
}

/// 1024 位滑动窗口，和 WireGuard 一样：乱序照收，重复的和落在窗口前的丢掉。
final class DeskReplay {
  private var last: UInt64 = 0
  private var bits = [UInt64](repeating: 0, count: 16)

  func reset() {
    last = 0
    bits = [UInt64](repeating: 0, count: 16)
  }

  func accept(_ n: UInt64) -> Bool {
    if n == 0 { return false }
    if last == 0 {
      last = n
      bits[0] = 1
      return true
    }
    if n > last {
      let shift = n - last
      if shift >= 1024 {
        bits = [UInt64](repeating: 0, count: 16)
      } else {
        self.shift(shift)
      }
      last = n
      bits[0] |= 1
      return true
    }
    let back = last - n
    if back >= 1024 { return false }
    let index = Int(back / 64)
    let bit = back % 64
    if bits[index] & (UInt64(1) << bit) != 0 { return false }
    bits[index] |= UInt64(1) << bit
    return true
  }

  private func shift(_ n: UInt64) {
    let words = Int(n / 64)
    let bitsn = n % 64
    var next = [UInt64](repeating: 0, count: 16)
    // 位号是离 last 的距离：last 前进 n，每一位往高处挪 n
    for i in words ..< 16 {
      let from = i - words
      next[i] = bits[from] << bitsn
      if bitsn != 0, from > 0 {
        next[i] |= bits[from - 1] >> (64 - bitsn)
      }
    }
    bits = next
  }
}

/// 码率照 Moonlight 的做法：按 250 ms 分桶记字节，平均只取最近 2 秒里已经满了的桶，峰值看 10 秒。
/// 只看 1 秒的话，一个关键帧或一阵补发就让读数跳一下。
struct DeskRate {
  static let bucket = 0.25
  private static let count = 40
  private var slots = [(index: Int, bytes: Int)](repeating: (-1, 0), count: count)

  mutating func add(_ bytes: Int, at now: Double) {
    let index = Int(now / Self.bucket)
    let slot = index % Self.count
    if slots[slot].index != index { slots[slot] = (index, 0) }
    slots[slot].bytes += bytes
  }

  /// 最近 2 秒的平均，比特每秒。没包来的桶按 0 算。
  func average(at now: Double) -> Double {
    let current = Int(now / Self.bucket)
    let span = Int(2 / Self.bucket)
    var bytes = 0
    for index in (current - span)..<current {
      let slot = slots[index % Self.count]
      if slot.index == index { bytes += slot.bytes }
    }
    return Double(bytes) * 8 / 2
  }

  /// 10 秒里最满的一个桶，比特每秒。
  func peak(at now: Double) -> Double {
    let current = Int(now / Self.bucket)
    var most = 0
    for slot in slots where slot.index < current && current - slot.index <= Self.count {
      most = max(most, slot.bytes)
    }
    return Double(most) * 8 / Self.bucket
  }

  mutating func reset() {
    slots = [(index: Int, bytes: Int)](repeating: (-1, 0), count: Self.count)
  }
}

struct DeskShown {
  var fps = -1.0
  var received = 0.0
  var bitrate = 0.0
  var peak = 0.0
  var still = false
  var decodeMs = 0.0
}

struct DeskAccessUnit {
  let nals: [Data]
  let frame: UInt64
  let capture: Int64
  let key: Bool
  let ltr: Bool
  let recovery: Bool
  var silent = false
}

protocol DeskDepacketizer: AnyObject {
  func push(_ plain: Data) -> DeskAccessUnit?
  func clearFrame()
  func reset()
}

/// H.264（RFC 6184）留到能开低延迟码率控制再做。现在工厂对它返回空。
func makeDepacketizer(_ codec: DeskCodec) -> DeskDepacketizer? {
  switch codec {
  case .hevc:
    return HevcDepacketizer()
  case .h264:
    return nil
  }
}

final class HevcDepacketizer: DeskDepacketizer {
  private var frame: UInt64 = 0
  private var capture: Int64 = 0
  private var key = false
  private var ltr = false
  private var recovery = false
  private var expect: UInt16 = 0
  private var have = false
  private var broken = false
  private var seenFrameStart = false
  private var nals: [Data] = []
  private var fu = Data()

  func clearFrame() {
    have = false
    broken = false
    nals = []
    fu = Data()
  }

  func reset() {
    clearFrame()
    seenFrameStart = false
  }

  func push(_ plain: Data) -> DeskAccessUnit? {
    guard plain.count >= 17 + 12 else { return nil }
    let base = plain.startIndex
    let flags = plain[base]
    let key = flags & 1 != 0
    let ltr = flags & 2 != 0
    let recovery = flags & 4 != 0
    let frameStart = flags & 8 != 0
    if frameStart { seenFrameStart = true }
    let number = beU64(plain, 1)
    let capture = Int64(bitPattern: beU64(plain, 9))
    let seq = beU16(plain, 19)
    let marker = plain[base + 18] & 0x80 != 0
    let payload = plain.subdata(in: (base + 29) ..< plain.endIndex)
    if !have || number != frame {
      frame = number
      self.capture = capture
      self.key = key
      self.ltr = ltr
      self.recovery = recovery
      expect = seq
      have = true
      broken = seenFrameStart && !frameStart
      nals = []
      fu = Data()
    } else if seq != expect {
      broken = true
      fu = Data()
      nals = []
      expect = seq
      return nil
    }
    expect = expect &+ 1
    take(payload)
    guard marker else { return nil }
    have = false
    if broken || !fu.isEmpty { return nil }
    return DeskAccessUnit(
      nals: nals.filter { !$0.isEmpty },
      frame: frame,
      capture: self.capture,
      key: self.key,
      ltr: self.ltr,
      recovery: self.recovery
    )
  }

  private func take(_ payload: Data) {
    if payload.count >= 3, ((payload[0] >> 1) & 0x3f) == 49 {
      let start = payload[2] & 0x80 != 0
      let end = payload[2] & 0x40 != 0
      let piece = payload.subdata(in: 3 ..< payload.count)
      if start {
        fu = piece
      } else if fu.isEmpty {
        broken = true
        return
      } else {
        fu.append(piece)
      }
      if end, !broken {
        var nal = Data([payload[0], payload[1]])
        nal.append(fu)
        nal[0] = (payload[0] & 0x81) | ((payload[2] & 0x3f) << 1)
        nals.append(nal)
        fu = Data()
      }
      return
    }
    if !payload.isEmpty {
      nals.append(payload)
    }
  }
}

func nalType(_ nal: Data) -> UInt8 {
  nal.isEmpty ? 0 : (nal[nal.startIndex] >> 1) & 0x3f
}

struct DeskMiss {
  let found: Double
  var graceUntil: Double = 0
  var firstAsk: Double = 0
  var lastAsk: Double = 0
  var asked: Int = 0
}

struct DeskParityBlock {
  let baseSeq: UInt16
  let count: Int
  let lenXor: Int
  let bodyXor: Data
}

struct DeskBeatInfo {
  let timestamp: UInt64
  let inputAck: UInt64
  let echoMonoUs: UInt64?
  let holdUs: UInt64?
}

func deskParseParityBlock(_ plain: Data) -> DeskParityBlock? {
  guard plain.count >= 6 else { return nil }
  let base = plain.startIndex
  let baseSeq = beU16(plain, 0)
  let count = Int(plain[base + 2])
  guard count >= 1 && count <= 10 else { return nil }
  return DeskParityBlock(
    baseSeq: baseSeq,
    count: count,
    lenXor: Int(beU16(plain, 4)),
    bodyXor: plain.subdata(in: (base + 6) ..< plain.endIndex)
  )
}

func deskEncodeReport(
  highest: UInt64,
  loss: UInt32,
  packets: UInt32,
  queueUs: UInt64?,
  gapUs: UInt32,
  monoUs: UInt64,
  ackFrame: UInt64
) -> Data {
  var raw = Data()
  func put64(_ value: UInt64) {
    var x = value.bigEndian
    withUnsafeBytes(of: &x) { raw.append(contentsOf: $0) }
  }
  func put32(_ value: UInt32) {
    var x = value.bigEndian
    withUnsafeBytes(of: &x) { raw.append(contentsOf: $0) }
  }
  put64(highest)
  put32(loss)
  put32(packets)
  put64(queueUs ?? 0)
  put64(queueUs == nil ? 0 : 1)
  put32(gapUs)
  put64(monoUs)
  put64(ackFrame)
  return raw
}

func deskDecodeBeat(_ plain: Data) -> DeskBeatInfo? {
  guard plain.count >= 16 else { return nil }
  let ts = beU64(plain, 0)
  let ack = beU64(plain, 8)
  if plain.count >= 28 {
    return DeskBeatInfo(
      timestamp: ts,
      inputAck: ack,
      echoMonoUs: beU64(plain, 16),
      holdUs: UInt64(beU32(plain, 24))
    )
  }
  return DeskBeatInfo(timestamp: ts, inputAck: ack, echoMonoUs: nil, holdUs: nil)
}

func deskEncodeRefreshKeyframe(rttMs: Int) -> Data {
  let clamped = min(max(rttMs, 1), 1000)
  return Data([1, UInt8(clamped >> 8), UInt8(clamped & 0xff)])
}

func deskEncodeNack(_ seqs: [UInt16], start: Int = 0, end: Int? = nil) -> Data {
  let limit = end ?? seqs.count
  var raw = Data(capacity: (limit - start) * 2)
  for seq in seqs[start ..< limit] {
    raw.append(UInt8(seq >> 8))
    raw.append(UInt8(seq & 0xff))
  }
  return raw
}

func deskRelayRegister(token: Data) -> Data {
  var packet = Data([0x48, 0x52, 0x59, 0x31, 2])
  packet.append(token)
  return packet
}

/// 中转的探测包：'HRY1'、0x03，补零到 24 字节，和 internal/deskrelay 一致。
func deskRelayProbe() -> Data {
  var packet = Data([0x48, 0x52, 0x59, 0x31, 0x03])
  packet.append(Data(count: 19))
  return packet
}

func deskRelayPunch() -> Data {
  Data([0x48, 0x52, 0x59, 0x31, 0x05])
}

func deskIsRelayControl(_ data: Data) -> Bool {
  guard data.count >= 4 else { return false }
  let b = data.startIndex
  return data[b] == 0x48 && data[b + 1] == 0x52 && data[b + 2] == 0x59 && data[b + 3] == 0x31
}

/// 解析中转 ProbeReply（IPv4 11B 或 IPv6 23B），返回 "host:port" 文本；非合法回包返回 nil。
func deskParseRelayProbeReply(_ data: Data) -> String? {
  guard deskIsRelayControl(data), data.count >= 5 else { return nil }
  let b = data.startIndex
  guard data[b + 4] == 0x83 else { return nil }
  if data.count == 11 {
    let port = beU16(data, 9)
    return "\(data[b + 5]).\(data[b + 6]).\(data[b + 7]).\(data[b + 8]):\(port)"
  }
  if data.count == 23 {
    let port = beU16(data, 21)
    var addr = in6_addr()
    _ = withUnsafeMutableBytes(of: &addr) {
      data.copyBytes(to: $0, from: (b + 5) ..< (b + 21))
    }
    var buf = [CChar](repeating: 0, count: Int(INET6_ADDRSTRLEN))
    guard inet_ntop(AF_INET6, &addr, &buf, socklen_t(INET6_ADDRSTRLEN)) != nil else {
      return nil
    }
    return "[\(String(cString: buf))]:\(port)"
  }
  return nil
}

func deskSameAddr(_ a: sockaddr_in, _ b: sockaddr_in) -> Bool {
  a.sin_addr.s_addr == b.sin_addr.s_addr && a.sin_port == b.sin_port
}

/// "host:port" 形式的地址（中转）。
func deskResolveHostPort(_ text: String) -> sockaddr_in? {
  guard let colon = text.lastIndex(of: ":"), let port = UInt16(text[text.index(after: colon)...])
  else { return nil }
  return deskResolve(host: String(text[..<colon]), port: port)
}

func deskResolve(host: String, port: UInt16) -> sockaddr_in? {
  var addr = sockaddr_in()
  addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
  addr.sin_family = sa_family_t(AF_INET)
  addr.sin_port = port.bigEndian
  if host.withCString({ inet_pton(AF_INET, $0, &addr.sin_addr) }) == 1 {
    return addr
  }
  var hints = addrinfo()
  hints.ai_family = AF_INET
  hints.ai_socktype = SOCK_DGRAM
  var info: UnsafeMutablePointer<addrinfo>?
  let rc = getaddrinfo(host, String(port), &hints, &info)
  guard rc == 0, let info else { return nil }
  defer { freeaddrinfo(info) }
  guard let sa = info.pointee.ai_addr else { return nil }
  return sa.withMemoryRebound(to: sockaddr_in.self, capacity: 1) { $0.pointee }
}
