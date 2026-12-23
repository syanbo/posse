import XCTest
import UIKit
import Network
import Foundation

final class PosseRunnerTest: XCTestCase {
    private let stateLock = NSLock()
    private var shouldStop = false
    private var shuttingDown = false
    private var protectedDataAvailable = true
    private var cancelEpoch: UInt64 = 0
    private var screenW: Double = 393
    private var screenH: Double = 852
    private var screenScale: Double = 3
    private var screenInitialized = false
    private var lastScreenOrient: UIDeviceOrientation = .unknown

    private let controlQueue = DispatchQueue(label: "app.posse.iosrunner.control", attributes: .concurrent)
    private let uiQueue = DispatchQueue(label: "app.posse.iosrunner.ui")
    private var expectedToken: String = ""

    private func isStopped() -> Bool {
        stateLock.lock()
        defer { stateLock.unlock() }
        return shouldStop
    }

    private func isShuttingDown() -> Bool {
        stateLock.lock()
        defer { stateLock.unlock() }
        return shuttingDown || shouldStop
    }

    private func beginShutdown() {
        stateLock.lock()
        shuttingDown = true
        cancelEpoch &+= 1
        stateLock.unlock()
    }

    private func finishStop() {
        stateLock.lock()
        shouldStop = true
        stateLock.unlock()
    }

    private func bumpCancelEpoch() -> UInt64 {
        stateLock.lock()
        cancelEpoch &+= 1
        let v = cancelEpoch
        stateLock.unlock()
        return v
    }

    private func currentCancelEpoch() -> UInt64 {
        stateLock.lock()
        defer { stateLock.unlock() }
        return cancelEpoch
    }

    private func setProtectedDataAvailable(_ avail: Bool) {
        stateLock.lock()
        protectedDataAvailable = avail
        stateLock.unlock()
    }

    private func isProtectedDataAvailable() -> Bool {
        stateLock.lock()
        defer { stateLock.unlock() }
        return protectedDataAvailable
    }

    private func cachedScreenInfo() -> (w: Double, h: Double, scale: Double) {
        stateLock.lock()
        defer { stateLock.unlock() }
        return (screenW, screenH, screenScale)
    }

    // 宿主 PosseIOSRunner-Runner.app 无 UILaunchScreen 时运行在 320x480 兼容模式，
    // UIScreen.main.bounds 与 nativeBounds 均会被系统缩小；优先读取 SpringBoard 的真实屏幕 frame（完全免疫兼容模式且兼容 Display Zoom/mini/横屏），
    // 仅在 SpringBoard 尚未就绪时回退 nativeBounds / nativeScale。
    private static func realLogicalScreenInfo() -> (Double, Double, Double) {
        let screen = UIScreen.main
        let nativeScale = Double(screen.nativeScale)
        let uiScale = Double(screen.scale)
        let effScale = nativeScale > 0 ? nativeScale : (uiScale > 0 ? uiScale : 3.0)

        let sbSize = XCUIApplication(bundleIdentifier: "com.apple.springboard").frame.size
        var w = Double(sbSize.width)
        var h = Double(sbSize.height)
        if w <= 0 || h <= 0 {
            let nb = screen.nativeBounds.size
            if nb.width > 0 && nb.height > 0 && nativeScale > 0 {
                w = Double(nb.width) / nativeScale
                h = Double(nb.height) / nativeScale
            } else {
                let b = screen.bounds.size
                w = Double(b.width)
                h = Double(b.height)
            }
        }
        let orient = XCUIDevice.shared.orientation
        if (orient == .landscapeLeft || orient == .landscapeRight) && h > w {
            swap(&w, &h)
        } else if (orient == .portrait || orient == .portraitUpsideDown) && w > h {
            swap(&w, &h)
        }
        return (w, h, effScale)
    }

    private func updateScreenInfo(w: Double, h: Double, scale: Double, orient: UIDeviceOrientation? = nil) {
        stateLock.lock()
        if w > 0 { screenW = w }
        if h > 0 { screenH = h }
        if scale > 0 { screenScale = scale }
        if w > 0 && h > 0 { screenInitialized = true }
        if let o = orient, o != .unknown && o != .faceUp && o != .faceDown {
            lastScreenOrient = o
        } else if w > 0 && h > 0 {
            // /observe 回写 rootFrame 且轴向与已缓存朝向冲突时，重置 lastScreenOrient，
            // 确保下次拿起进入明确朝向时必触发刷新。
            let isLastPortrait = (lastScreenOrient == .portrait || lastScreenOrient == .portraitUpsideDown)
            let isLastLandscape = (lastScreenOrient == .landscapeLeft || lastScreenOrient == .landscapeRight)
            if (w > h && isLastPortrait) || (h > w && isLastLandscape) {
                lastScreenOrient = .unknown
            }
        }
        stateLock.unlock()
    }

    private func invalidateScreenInfo() {
        stateLock.lock()
        screenInitialized = false
        lastScreenOrient = .unknown
        stateLock.unlock()
    }

    // 仅在首次初始化或屏幕物理朝向真正改变时跨进程读取 SpringBoard frame，
    // 消除每次 /tap /dragpath /observe 重复触发 SpringBoard IPC（单步省 ~150~300ms）。
    private func refreshScreenInfoIfNeeded() {
        let curOrient = XCUIDevice.shared.orientation
        let isKnownAxis = (curOrient == .portrait || curOrient == .portraitUpsideDown || curOrient == .landscapeLeft || curOrient == .landscapeRight)
        stateLock.lock()
        let needRefresh = !screenInitialized || screenW <= 0 || screenH <= 0 || (isKnownAxis && curOrient != lastScreenOrient)
        stateLock.unlock()
        if needRefresh {
            let (curW, curH, curScale) = Self.realLogicalScreenInfo()
            updateScreenInfo(w: curW, h: curH, scale: curScale, orient: curOrient)
        }
    }

    override func setUpWithError() throws {
        continueAfterFailure = true
    }

    func testRunServer() throws {
        let env = ProcessInfo.processInfo.environment
        expectedToken = env["POSSE_RUNNER_TOKEN"] ?? ""
        let requestedPort = UInt16(env["POSSE_RUNNER_PORT"] ?? "0") ?? 0

        refreshScreenInfoIfNeeded()

        // 在主线程读取初始受保护数据状态并监听通知，避免后台 controlQueue 访问 @MainActor UIApplication.shared。
        setProtectedDataAvailable(UIApplication.shared.isProtectedDataAvailable)
        let nc = NotificationCenter.default
        let obsLock = nc.addObserver(forName: UIApplication.protectedDataWillBecomeUnavailableNotification, object: nil, queue: .main) { [weak self] _ in
            self?.setProtectedDataAvailable(false)
        }
        let obsUnlock = nc.addObserver(forName: UIApplication.protectedDataDidBecomeAvailableNotification, object: nil, queue: .main) { [weak self] _ in
            self?.setProtectedDataAvailable(true)
        }
        defer {
            nc.removeObserver(obsLock)
            nc.removeObserver(obsUnlock)
        }

        let params = NWParameters.tcp
        let nwPort: NWEndpoint.Port = requestedPort > 0 ? (NWEndpoint.Port(rawValue: requestedPort) ?? .any) : .any
        params.requiredLocalEndpoint = NWEndpoint.hostPort(
            host: NWEndpoint.Host("127.0.0.1"),
            port: nwPort
        )
        let listener = try NWListener(using: params)
        listener.stateUpdateHandler = { state in
            if case .ready = state {
                let boundPort = listener.port?.rawValue ?? requestedPort
                NSLog("POSSE_RUNNER_READY port=%d", boundPort)
                print("POSSE_RUNNER_READY port=\(boundPort)")
                fflush(stdout)
            }
        }
        listener.newConnectionHandler = { [weak self] conn in
            self?.handleConnection(conn)
        }
        listener.start(queue: controlQueue)
        defer { listener.cancel() }

        // XCTest 运行在主线程，必须持续驱动 RunLoop，否则 DispatchQueue.main 与 XCUIApplication 会死锁。
        while !isStopped() {
            RunLoop.current.run(mode: .default, before: Date(timeIntervalSinceNow: 0.05))
        }
    }

    private func handleConnection(_ conn: NWConnection) {
        conn.start(queue: controlQueue)
        readHTTPRequest(conn: conn, buffer: Data())
    }

    private func readHTTPRequest(conn: NWConnection, buffer: Data) {
        let maxRequestBytes = 2 * 1024 * 1024
        conn.receive(minimumIncompleteLength: 1, maximumLength: 65536) { [weak self] data, _, isComplete, err in
            guard let self = self else { conn.cancel(); return }
            if err != nil {
                conn.cancel()
                return
            }
            var acc = buffer
            if let chunk = data, !chunk.isEmpty {
                acc.append(chunk)
            }
            if acc.count > maxRequestBytes {
                self.sendJSON(conn, status: 413, obj: ["ok": false, "error": "request too large"])
                return
            }
            let sep = Data("\r\n\r\n".utf8)
            if let headerRange = acc.range(of: sep) {
                let headerData = acc[..<headerRange.lowerBound]
                let bodyStart = headerRange.upperBound
                guard let headerText = String(data: headerData, encoding: .utf8) else {
                    conn.cancel()
                    return
                }
                let lines = headerText.components(separatedBy: "\r\n")
                var contentLength = 0
                for line in lines.dropFirst() {
                    if let idx = line.firstIndex(of: ":") {
                        let k = line[..<idx].trimmingCharacters(in: .whitespaces).lowercased()
                        if k == "content-length" {
                            let v = line[line.index(after: idx)...].trimmingCharacters(in: .whitespaces)
                            guard let parsed = Int(v), parsed >= 0 else {
                                self.sendJSON(conn, status: 400, obj: ["ok": false, "error": "invalid content-length"])
                                return
                            }
                            contentLength = parsed
                        }
                    }
                }
                if bodyStart + contentLength > maxRequestBytes {
                    self.sendJSON(conn, status: 413, obj: ["ok": false, "error": "request too large"])
                    return
                }
                let haveBody = acc.count - bodyStart
                if haveBody >= contentLength {
                    let bodyData = Data(acc[bodyStart..<(bodyStart + contentLength)])
                    self.dispatchHTTPRequest(conn: conn, headerLines: lines, bodyData: bodyData)
                    return
                }
                // 客户端在写完 Content-Length 之前断开连接（半包），直接丢弃绝不执行残缺请求。
                if isComplete {
                    conn.cancel()
                    return
                }
            }
            if isComplete {
                conn.cancel()
                return
            }
            self.readHTTPRequest(conn: conn, buffer: acc)
        }
    }

    private func dispatchHTTPRequest(conn: NWConnection, headerLines: [String], bodyData: Data) {
        guard let reqLine = headerLines.first else { conn.cancel(); return }
        let parts = reqLine.split(separator: " ")
        guard parts.count >= 2 else { conn.cancel(); return }
        let method = String(parts[0])
        let target = String(parts[1])

        // 严格 fail-closed 常量时间校验 X-Posse-Token（未注入 Token 时一律拒绝）。
        var gotToken = ""
        for line in headerLines.dropFirst() {
            if let idx = line.firstIndex(of: ":") {
                let k = line[..<idx].trimmingCharacters(in: .whitespaces).lowercased()
                if k == "x-posse-token" {
                    gotToken = line[line.index(after: idx)...].trimmingCharacters(in: .whitespaces)
                }
            }
        }
        if expectedToken.isEmpty || !constTimeEqual(gotToken, expectedToken) {
            sendJSON(conn, status: 401, obj: ["ok": false, "error": "unauthorized"])
            return
        }

        let pathParts = target.split(separator: "?", maxSplits: 1)
        let path = String(pathParts[0])
        let queryStr = pathParts.count > 1 ? String(pathParts[1]) : ""
        let queryParams = parseQuery(queryStr)

        // 轻量控制面接口直接在 controlQueue 响应，绝不被主线程 AX 快照或长手势阻塞。
        switch (method, path) {
        case ("GET", "/status"):
            let sc = cachedScreenInfo()
            sendJSON(conn, status: 200, obj: [
                "ok": true,
                "ready": !isShuttingDown(),
                "pid": ProcessInfo.processInfo.processIdentifier,
                "cancelEpoch": currentCancelEpoch(),
                "screen": ["w": sc.w, "h": sc.h, "scale": sc.scale]
            ])
            return
        case ("GET", "/locked"):
            sendJSON(conn, status: 200, obj: ["ok": true, "locked": !isProtectedDataAvailable()])
            return
        case ("POST", "/cancel"):
            let epoch = bumpCancelEpoch()
            sendJSON(conn, status: 200, obj: ["ok": true, "cancelEpoch": epoch])
            return
        case ("POST", "/shutdown"):
            beginShutdown()
            sendJSON(conn, status: 200, obj: ["ok": true, "shuttingDown": true])
            // 等串行 uiQueue 排空正在执行项后再结束主线程 RunLoop，避免 DispatchQueue.main.sync 竞态挂死。
            uiQueue.async { [weak self] in
                self?.finishStop()
            }
            controlQueue.asyncAfter(deadline: .now() + 0.25) { [weak self] in
                self?.finishStop()
            }
            return
        default:
            break
        }

        let reqEpoch = currentCancelEpoch()
        let jsonBody = (try? JSONSerialization.jsonObject(with: bodyData)) as? [String: Any] ?? [:]

        // UI / AX 操作在串行 uiQueue 排队并在主线程同步执行，入队后若 cancelEpoch 已推进或已关停则立即放弃执行。
        uiQueue.async { [weak self] in
            guard let self = self else { conn.cancel(); return }
            if self.isShuttingDown() || self.currentCancelEpoch() != reqEpoch {
                self.sendJSON(conn, status: 409, obj: [
                    "ok": false,
                    "canceled": true,
                    "error": "action canceled by user takeover"
                ])
                return
            }

            var status = 200
            var result: [String: Any] = ["ok": false, "error": "not found"]
            DispatchQueue.main.sync {
                self.refreshScreenInfoIfNeeded()

                switch (method, path) {
                case ("GET", "/observe"):
                    let bundle = queryParams["bundle"]
                    let maxDepth = Int(queryParams["maxDepth"] ?? "") ?? 24
                    let maxNodes = Int(queryParams["maxNodes"] ?? "") ?? 400
                    result = AXSnapshot.capture(bundle: bundle, maxDepth: maxDepth, maxNodes: maxNodes)
                    if let rf = result["rootFrame"] as? [String: Any],
                       let rw = rf["w"] as? Double, let rh = rf["h"] as? Double,
                       rw > 0, rh > 0 {
                        let sc = (result["scale"] as? Double) ?? 3.0
                        self.updateScreenInfo(w: rw, h: rh, scale: sc)
                    }

                case ("POST", "/tap"):
                    guard let x = Self.num(jsonBody["x"]), let y = Self.num(jsonBody["y"]) else {
                        status = 400
                        result = ["ok": false, "error": "x and y are required"]
                        return
                    }
                    let isDouble = (jsonBody["double"] as? Bool) ?? false
                    result = InputSynthesizer.tap(x: x, y: y, doubleTap: isDouble)

                case ("POST", "/press"):
                    guard let x = Self.num(jsonBody["x"]), let y = Self.num(jsonBody["y"]) else {
                        status = 400
                        result = ["ok": false, "error": "x and y are required"]
                        return
                    }
                    let durationMs = Self.intNum(jsonBody["durationMs"]) ?? 650
                    result = InputSynthesizer.press(x: x, y: y, durationMs: durationMs)

                case ("POST", "/swipe"):
                    guard let x1 = Self.num(jsonBody["x1"]), let y1 = Self.num(jsonBody["y1"]),
                          let x2 = Self.num(jsonBody["x2"]), let y2 = Self.num(jsonBody["y2"]) else {
                        status = 400
                        result = ["ok": false, "error": "x1, y1, x2, y2 are required"]
                        return
                    }
                    let durationMs = Self.intNum(jsonBody["durationMs"]) ?? 300
                    result = InputSynthesizer.swipe(x1: x1, y1: y1, x2: x2, y2: y2, durationMs: durationMs)

                case ("POST", "/dragpath"):
                    guard let rawPts = jsonBody["points"] as? [[String: Any]], rawPts.count >= 2 else {
                        status = 400
                        result = ["ok": false, "error": "at least 2 points are required"]
                        return
                    }
                    var pts: [InputSynthesizer.PathPoint] = []
                    for p in rawPts {
                        guard let x = Self.num(p["x"]), let y = Self.num(p["y"]) else { continue }
                        let tMs = Self.intNum(p["tMs"]) ?? 0
                        pts.append(InputSynthesizer.PathPoint(x: x, y: y, tMs: tMs))
                    }
                    if pts.count < 2 {
                        status = 400
                        result = ["ok": false, "error": "invalid dragpath points"]
                        return
                    }
                    result = InputSynthesizer.dragPath(points: pts)

                case ("POST", "/pinch"):
                    guard let cx = Self.num(jsonBody["cx"]), let cy = Self.num(jsonBody["cy"]),
                          let scale = Self.num(jsonBody["scale"]) else {
                        status = 400
                        result = ["ok": false, "error": "cx, cy, scale are required"]
                        return
                    }
                    let durationMs = Self.intNum(jsonBody["durationMs"]) ?? 300
                    result = InputSynthesizer.pinch(cx: cx, cy: cy, scale: scale, durationMs: durationMs)

                case ("POST", "/type"):
                    guard let text = jsonBody["text"] as? String else {
                        status = 400
                        result = ["ok": false, "error": "text is required"]
                        return
                    }
                    let clear = (jsonBody["clear"] as? Bool) ?? false
                    let enter = (jsonBody["enter"] as? Bool) ?? false
                    let x = Self.num(jsonBody["x"])
                    let y = Self.num(jsonBody["y"])
                    let bundle = jsonBody["bundle"] as? String
                    result = InputSynthesizer.typeText(text: text, x: x, y: y, clear: clear, enter: enter, bundle: bundle)

                case ("POST", "/key"):
                    guard let key = jsonBody["key"] as? String, !key.isEmpty else {
                        status = 400
                        result = ["ok": false, "error": "key is required"]
                        return
                    }
                    let bundle = jsonBody["bundle"] as? String
                    let mods = jsonBody["mods"] as? [String] ?? []
                    result = InputSynthesizer.pressKey(key: key, bundle: bundle, mods: mods)
                    if key.lowercased() == "home" {
                        self.invalidateScreenInfo()
                    }

                case ("POST", "/activate"):
                    guard let bundle = jsonBody["bundle"] as? String, !bundle.isEmpty else {
                        status = 400
                        result = ["ok": false, "error": "bundle is required"]
                        return
                    }
                    XCUIApplication(bundleIdentifier: bundle).activate()
                    self.invalidateScreenInfo()
                    result = ["ok": true, "bundle": bundle]

                case ("POST", "/alert"):
                    let action = (jsonBody["action"] as? String) ?? "buttons"
                    let label = jsonBody["label"] as? String
                    result = AlertHandler.handleAlert(action: action, label: label)

                case ("POST", "/perform"):
                    guard let x = Self.num(jsonBody["x"]), let y = Self.num(jsonBody["y"]) else {
                        status = 400
                        result = ["ok": false, "error": "x and y are required"]
                        return
                    }
                    let action = (jsonBody["action"] as? String) ?? "toggle"
                    let value = Self.num(jsonBody["value"])
                    let bundle = jsonBody["bundle"] as? String
                    result = AlertHandler.handlePerform(x: x, y: y, action: action, value: value, bundle: bundle)

                default:
                    status = 404
                    result = ["ok": false, "error": "not found"]
                }
            }
            self.sendJSON(conn, status: status, obj: result)
        }
    }

    private static func num(_ any: Any?) -> Double? {
        if let d = any as? Double { return d }
        if let i = any as? Int { return Double(i) }
        if let n = any as? NSNumber { return n.doubleValue }
        return nil
    }

    private static func intNum(_ any: Any?) -> Int? {
        if let i = any as? Int { return i }
        if let d = any as? Double { return Int(d) }
        if let n = any as? NSNumber { return n.intValue }
        return nil
    }

    private func parseQuery(_ q: String) -> [String: String] {
        var out: [String: String] = [:]
        guard !q.isEmpty else { return out }
        for kv in q.split(separator: "&") {
            let pair = kv.split(separator: "=", maxSplits: 1)
            let k = String(pair[0]).removingPercentEncoding ?? String(pair[0])
            let v = pair.count > 1 ? (String(pair[1]).removingPercentEncoding ?? String(pair[1])) : ""
            out[k] = v
        }
        return out
    }

    private func constTimeEqual(_ a: String, _ b: String) -> Bool {
        let ab = Array(a.utf8), bb = Array(b.utf8)
        guard ab.count == bb.count else { return false }
        var diff: UInt8 = 0
        for i in 0..<ab.count { diff |= ab[i] ^ bb[i] }
        return diff == 0
    }

    private func sendJSON(_ conn: NWConnection, status: Int, obj: [String: Any]) {
        let body = (try? JSONSerialization.data(withJSONObject: obj)) ?? Data("{}".utf8)
        let reason: String
        switch status {
        case 200: reason = "OK"
        case 400: reason = "Bad Request"
        case 401: reason = "Unauthorized"
        case 404: reason = "Not Found"
        case 409: reason = "Conflict"
        case 413: reason = "Payload Too Large"
        default: reason = "Error"
        }
        let hdr = "HTTP/1.1 \(status) \(reason)\r\nContent-Type: application/json\r\nContent-Length: \(body.count)\r\nConnection: close\r\n\r\n"
        var resp = Data(hdr.utf8)
        resp.append(body)
        conn.send(content: resp, completion: .contentProcessed { _ in
            conn.cancel()
        })
    }
}
