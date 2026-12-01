// desksession 直接跑手机插件里的 DeskSession，测的就是手机上那份收包、重排、补发、解码，每秒打一行统计。
// 用 desk cast 的固定测试密钥，配 deskshape 造差网络：
//
//	xcrun swiftc -O -o /tmp/desksession tools/desksession/main.swift mobile/ios/Runner/DeskSession.swift
//	posse desk cast --addr 127.0.0.1:47991 &
//	go run ./tools/deskshape --listen 127.0.0.1:45991 --forward 127.0.0.1:47991 --rate 500kbps --loss 0.05 --delay 150ms &
//	/tmp/desksession --port 45991 --seconds 60 [--no-nack] [--dump DIR]
//
// --dump 每秒把最近解码出的一帧存成 DIR/t<第几秒>.png，拿去和截图比清晰度（ffmpeg 的 psnr、ssim）。
import CoreImage
import CryptoKit
import Foundation

setvbuf(stdout, nil, _IOLBF, 0)
var port: UInt16 = 47991
var seconds: Double = 0
var nack = true
var dump: String?
var measureStart: Double = 2.0
var measureEnd: Double = 15.0
var summaryJSON: String?
var measureInputRtt = false
var args = Array(CommandLine.arguments.dropFirst())
while !args.isEmpty {
  let arg = args.removeFirst()
  switch arg {
  case "--port": port = UInt16(args.isEmpty ? "" : args.removeFirst()) ?? port
  case "--seconds": seconds = Double(args.isEmpty ? "" : args.removeFirst()) ?? 0
  case "--no-nack": nack = false
  case "--dump": dump = args.isEmpty ? nil : args.removeFirst()
  case "--measure-start": measureStart = Double(args.isEmpty ? "" : args.removeFirst()) ?? measureStart
  case "--measure-end": measureEnd = Double(args.isEmpty ? "" : args.removeFirst()) ?? measureEnd
  case "--summary-json": summaryJSON = args.isEmpty ? nil : args.removeFirst()
  case "--measure-input-rtt": measureInputRtt = true
  default:
    print("usage: desksession [--port N] [--seconds N] [--no-nack] [--dump DIR] [--measure-start S] [--measure-end S] [--summary-json PATH] [--measure-input-rtt]")
    exit(2)
  }
}

let material = HKDF<SHA256>.deriveKey(
  inputKeyMaterial: SymmetricKey(data: Data("posse-desk-test-secret-32bytes!".utf8)),
  salt: Data("posse-desk-nonce".utf8), info: Data("posse-desk/v1".utf8), outputByteCount: 64
).withUnsafeBytes { Data($0) }
guard let peer = deskResolve(host: "127.0.0.1", port: port),
  let session = try? DeskSession(
    toMobile: material.prefix(32), toMac: material.suffix(32), peers: [peer], relay: nil,
    relayToken: nil, codec: .hevc, nack: nack)
else {
  print("desksession: cannot start")
  exit(1)
}
let lock = NSLock()
var frames = 0
var total = 0
var frameTimes: [Double] = []
var last: [String: Any] = [:]
var latest: CVPixelBuffer?
let images = CIContext()
var shot = 0
var inputArmed = false
var inputTargetBit = 0
var inputSendMono: Double = 0
var inputRttsMs: [Double] = []

func encodeMoveInput(x: UInt16, y: UInt16) -> Data {
  var d = Data(capacity: 7)
  d.append(1) // version
  d.append(1) // count
  d.append(1) // EventMove
  d.append(UInt8(x & 0xff))
  d.append(UInt8(x >> 8))
  d.append(UInt8(y & 0xff))
  d.append(UInt8(y >> 8))
  return d
}

func sampleEchoBit(_ image: CVPixelBuffer) -> Int {
  CVPixelBufferLockBaseAddress(image, .readOnly)
  defer { CVPixelBufferUnlockBaseAddress(image, .readOnly) }
  guard let base = CVPixelBufferGetBaseAddressOfPlane(image, 0) else { return 0 }
  let stride = CVPixelBufferGetBytesPerRowOfPlane(image, 0)
  let h = CVPixelBufferGetHeightOfPlane(image, 0)
  let w = CVPixelBufferGetWidthOfPlane(image, 0)
  let py = min(8, max(h - 1, 0))
  let px = min(8, max(w - 1, 0))
  let yVal = base.load(fromByteOffset: py * stride + px, as: UInt8.self)
  return yVal > 130 ? 1 : 0
}

session.onFrame = { image in
  let monoSec = Double(DispatchTime.now().uptimeNanoseconds) / 1e9
  let bit = measureInputRtt ? sampleEchoBit(image) : 0
  lock.lock()
  latest = image
  frames += 1
  total += 1
  frameTimes.append(monoSec)
  if measureInputRtt, inputArmed, bit == inputTargetBit {
    inputRttsMs.append((monoSec - inputSendMono) * 1000.0)
    inputArmed = false
  }
  lock.unlock()
}
session.onStats = { stats in
  lock.lock()
  last = stats
  lock.unlock()
}
session.start()
print("desksession -> 127.0.0.1:\(port) nack=\(nack)")
let started = CFAbsoluteTimeGetCurrent()
var inputThreadDone = false
if measureInputRtt {
  let driver = Thread {
    var nextBit = 0
    while true {
      Thread.sleep(forTimeInterval: 0.15)
      lock.lock()
      let done = inputThreadDone
      let firstTime = frameTimes.first
      lock.unlock()
      if done { break }
      let nowMono = Double(DispatchTime.now().uptimeNanoseconds) / 1e9
      guard let firstTime, nowMono >= firstTime + 1.0 else { continue }
      nextBit = 1 - nextBit
      let x: UInt16 = nextBit == 1 ? 50000 : 10000
      lock.lock()
      inputTargetBit = nextBit
      inputSendMono = Double(DispatchTime.now().uptimeNanoseconds) / 1e9
      inputArmed = true
      lock.unlock()
      session.sendInput(encodeMoveInput(x: x, y: 10000))
    }
  }
  driver.start()
}
while seconds <= 0 || CFAbsoluteTimeGetCurrent() - started < seconds {
  Thread.sleep(forTimeInterval: 1)
  lock.lock()
  print(
    String(
      format: "t=%.0fs decoded=%d total=%d loss=%d recoveries=%d ltr=%d parity=%d silent=%d rtt=%.1fms bitrate=%.0fkbps",
      CFAbsoluteTimeGetCurrent() - started, frames, total, last["loss"] as? Int ?? 0,
      last["recoveries"] as? Int ?? 0, last["ltrRecoveries"] as? Int ?? 0,
      last["parityRecovered"] as? Int ?? 0, last["silentDecoded"] as? Int ?? 0,
      last["rttMs"] as? Double ?? 0, (last["bitrate"] as? Double ?? 0) / 1000))
  frames = 0
  let image = latest
  lock.unlock()
  if let dump, let image {
    shot += 1
    let url = URL(fileURLWithPath: dump).appendingPathComponent(String(format: "t%02d.png", shot))
    try? images.writePNGRepresentation(
      of: CIImage(cvPixelBuffer: image), to: url, format: .RGBA8,
      colorSpace: CGColorSpace(name: CGColorSpace.sRGB)!)
  }
}
lock.lock()
inputThreadDone = true
lock.unlock()
session.requestStop()
session.waitUntilStopped()

lock.lock()
let times = frameTimes
let finalStats = last
let inputSamples = inputRttsMs
lock.unlock()

let first = times.first ?? 0
let window = times.filter { $0 >= first + measureStart && $0 <= first + measureEnd }
var gapsMs: [Double] = []
if window.count >= 2 {
  gapsMs.reserveCapacity(window.count - 1)
  for i in 1 ..< window.count {
    gapsMs.append((window[i] - window[i - 1]) * 1000.0)
  }
}
let sorted = gapsMs.sorted()
func percentile(_ values: [Double], _ p: Double) -> Double {
  guard !values.isEmpty else { return 0 }
  let idx = min(max(Int(ceil(Double(values.count) * p)) - 1, 0), values.count - 1)
  return values[idx]
}
let span = window.count >= 2 ? max(window.last! - window.first!, 0.001) : 0.0
let avgFps = span > 0 ? Double(window.count - 1) / span : 0.0
let p50Ms = percentile(sorted, 0.50)
let p95Ms = percentile(sorted, 0.95)
let p99Ms = percentile(sorted, 0.99)
let maxMs = sorted.last ?? 0.0
let stallsOver50Ms = gapsMs.filter { $0 > 50.0 }.count
let stallsOver80Ms = gapsMs.filter { $0 > 80.0 }.count
let loss = finalStats["loss"] as? Int ?? 0
let recoveries = finalStats["recoveries"] as? Int ?? 0
let ltrRecoveries = finalStats["ltrRecoveries"] as? Int ?? 0
let parityRecovered = finalStats["parityRecovered"] as? Int ?? 0
let decodeErrors = finalStats["decodeErrors"] as? Int ?? 0
let silentDecoded = finalStats["silentDecoded"] as? Int ?? 0
let rttMs = finalStats["rttMs"] as? Double ?? 0.0
let lastGapMs = gapsMs.last ?? 0.0
let sortedInput = inputSamples.sorted()
let inputLoopMedianMs = percentile(sortedInput, 0.50)
let inputLoopP95Ms = percentile(sortedInput, 0.95)

if measureInputRtt {
  print(
    String(
      format:
        "summary window=[%.1f,%.1f]s frames=%d avgFps=%.2f p50Ms=%.2f p95Ms=%.2f p99Ms=%.2f maxMs=%.2f lastGapMs=%.2f stallsOver50Ms=%d stallsOver80Ms=%d loss=%d recoveries=%d ltrRecoveries=%d parityRecovered=%d decodeErrors=%d silentDecoded=%d rttMs=%.2f inputLoopSamples=%d inputLoopMedianMs=%.2f inputLoopP95Ms=%.2f",
      measureStart, measureEnd, window.count, avgFps, p50Ms, p95Ms, p99Ms, maxMs, lastGapMs,
      stallsOver50Ms, stallsOver80Ms, loss, recoveries, ltrRecoveries, parityRecovered, decodeErrors, silentDecoded, rttMs,
      inputSamples.count, inputLoopMedianMs, inputLoopP95Ms))
} else {
  print(
    String(
      format:
        "summary window=[%.1f,%.1f]s frames=%d avgFps=%.2f p50Ms=%.2f p95Ms=%.2f p99Ms=%.2f maxMs=%.2f lastGapMs=%.2f stallsOver50Ms=%d stallsOver80Ms=%d loss=%d recoveries=%d ltrRecoveries=%d parityRecovered=%d decodeErrors=%d silentDecoded=%d rttMs=%.2f",
      measureStart, measureEnd, window.count, avgFps, p50Ms, p95Ms, p99Ms, maxMs, lastGapMs,
      stallsOver50Ms, stallsOver80Ms, loss, recoveries, ltrRecoveries, parityRecovered, decodeErrors, silentDecoded, rttMs))
}

if let summaryJSON {
  var summary: [String: Any] = [
    "avgFps": avgFps,
    "frames": window.count,
    "p50Ms": p50Ms,
    "p95Ms": p95Ms,
    "p99Ms": p99Ms,
    "maxMs": maxMs,
    "stallsOver50Ms": stallsOver50Ms,
    "stallsOver80Ms": stallsOver80Ms,
    "loss": loss,
    "recoveries": recoveries,
    "ltrRecoveries": ltrRecoveries,
    "parityRecovered": parityRecovered,
    "decodeErrors": decodeErrors,
    "silentDecoded": silentDecoded,
    "rttMs": rttMs,
  ]
  if measureInputRtt {
    summary["inputLoopSamples"] = inputSamples.count
    summary["inputLoopMedianMs"] = inputLoopMedianMs
    summary["inputLoopP95Ms"] = inputLoopP95Ms
  }
  if let data = try? JSONSerialization.data(withJSONObject: summary, options: [.prettyPrinted, .sortedKeys]) {
    try? data.write(to: URL(fileURLWithPath: summaryJSON))
  }
}
