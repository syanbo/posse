import XCTest
import UIKit
import Network
import Foundation

final class PosseRunnerTest: XCTestCase {
    private final class ConnState: @unchecked Sendable {
        // controlQueue 为并发队列，显式锁保护 idleTimer 与 closed，防止多协程 ARC 数据竞争与关闭后定时器泄漏。
        private let lock = NSLock()
        private var idleTimer: DispatchSourceTimer?
        private var closed = false

        func armTimer(queue: DispatchQueue, timeoutSec: Int, onTimeout: @escaping () -> Void) {
            lock.lock()
            if closed {
                lock.unlock()
                return
            }
            lock.unlock()

            // 先 resume 再入表，保证任何路径取出的定时器都已激活，绝不会触发 libdispatch 释放挂起对象崩溃。
            let newTimer = DispatchSource.makeTimerSource(queue: queue)
            newTimer.schedule(deadline: .now() + .seconds(timeoutSec))
            newTimer.setEventHandler(handler: onTimeout)
            newTimer.resume()

            lock.lock()
            if closed {
                lock.unlock()
                newTimer.cancel()
                return
            }
            let oldTimer = idleTimer
            idleTimer = newTimer
            lock.unlock()

            oldTimer?.cancel()
        }

        func cancelTimer() {
            lock.lock()
            let oldTimer = idleTimer
            idleTimer = nil
            lock.unlock()
            oldTimer?.cancel()
        }

        func closeAndCancelTimer() {
            lock.lock()
            closed = true
            let oldTimer = idleTimer
            idleTimer = nil
            lock.unlock()
            oldTimer?.cancel()
        }
    }

    private let stateLock = NSLock()
    private var shouldStop = false
    private var shuttingDown = false
    private var protectedDataAvailable = true
    private var cancelEpoch: UInt64 = 0
    private var screenW: Double = 393
    private var screenH: Double = 852
    private var portraitW: Double = 393
    private var portraitH: Double = 852
    private var screenScale: Double = 3
    private var screenInitialized = false
    private var cachedInterfaceOrient: Int = UIInterfaceOrientation.portrait.rawValue
    private var lastOrientCheckAt: CFAbsoluteTime = 0
    private var activeConns: [ObjectIdentifier: (NWConnection, ConnState)] = [:]

    private let controlQueue = DispatchQueue(label: "app.posse.iosrunner.control", attributes: .concurrent)
    private let uiQueue = DispatchQueue(label: "app.posse.iosrunner.ui")
    private var expectedToken: String = ""

    private static let idleConnTimeoutSec: Int = 90
    private static let maxRequestBytes: Int = 2 * 1024 * 1024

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

    private func beginShutdown(except keepConn: NWConnection) {
        stateLock.lock()
        shuttingDown = true
        cancelEpoch &+= 1
        let keepID = ObjectIdentifier(keepConn)
        var toCancel: [(NWConnection, ConnState)] = []
        for (id, entry) in activeConns where id != keepID {
            toCancel.append(entry)
        }
        stateLock.unlock()
        for (c, st) in toCancel {
            st.closeAndCancelTimer()
            c.cancel()
        }
    }

    private func registerConn(_ conn: NWConnection, state: ConnState) {
        stateLock.lock()
        activeConns[ObjectIdentifier(conn)] = (conn, state)
        stateLock.unlock()
    }

    private func unregisterConn(_ conn: NWConnection) {
        stateLock.lock()
        let entry = activeConns.removeValue(forKey: ObjectIdentifier(conn))
        stateLock.unlock()
        entry?.1.closeAndCancelTimer()
    }

    private func finishStop() {
        stateLock.lock()
        shouldStop = true
        let remaining = Array(activeConns.values)
        activeConns.removeAll()
        stateLock.unlock()
        for (c, st) in remaining {
            st.closeAndCancelTimer()
            c.cancel()
        }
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
        return (w, h, effScale)
    }

    private static func deviceToInterfaceOrientation(_ o: UIDeviceOrientation) -> Int? {
        switch o {
        case .portrait: return UIInterfaceOrientation.portrait.rawValue
        case .portraitUpsideDown: return UIInterfaceOrientation.portraitUpsideDown.rawValue
        case .landscapeLeft: return UIInterfaceOrientation.landscapeRight.rawValue
        case .landscapeRight: return UIInterfaceOrientation.landscapeLeft.rawValue
        default: return nil
        }
    }

    // 读取当前前景应用真实 UIInterfaceOrientation（仅在进入横屏或缓存过期时低频调用，避免每拍跨进程 XPC）。
    private static func queryForegroundInterfaceOrientation(wantLandscape: Bool?) -> Int {
        let targetBundle = AXSnapshot.activeForegroundBundleID()
        let app = XCUIApplication(bundleIdentifier: targetBundle)
        if app.responds(to: NSSelectorFromString("interfaceOrientation")) {
            if let val = app.value(forKey: "interfaceOrientation") as? Int, val >= 1 && val <= 4 {
                if let wantLand = wantLandscape {
                    let isLand = (val == UIInterfaceOrientation.landscapeLeft.rawValue || val == UIInterfaceOrientation.landscapeRight.rawValue)
                    if isLand == wantLand {
                        return val
                    }
                } else {
                    return val
                }
            }
        }
        if let mapped = deviceToInterfaceOrientation(XCUIDevice.shared.orientation) {
            if let wantLand = wantLandscape {
                let isLand = (mapped == UIInterfaceOrientation.landscapeLeft.rawValue || mapped == UIInterfaceOrientation.landscapeRight.rawValue)
                if isLand == wantLand {
                    return mapped
                }
            } else {
                return mapped
            }
        }
        if wantLandscape == true {
            return UIInterfaceOrientation.landscapeRight.rawValue
        }
        return UIInterfaceOrientation.portrait.rawValue
    }

    private func updateScreenInfo(w: Double, h: Double, scale: Double, interfaceOrient: Int? = nil) {
        stateLock.lock()
        if w > 0 && h > 0 {
            screenW = w
            screenH = h
            portraitW = min(w, h)
            portraitH = max(w, h)
            screenInitialized = true
        }
        if scale > 0 {
            screenScale = scale
        }
        if let io = interfaceOrient, io >= 1 && io <= 4 {
            cachedInterfaceOrient = io
            lastOrientCheckAt = CFAbsoluteTimeGetCurrent()
        }
        stateLock.unlock()
    }

    private func invalidateScreenInfo() {
        stateLock.lock()
        screenInitialized = false
        lastOrientCheckAt = 0
        stateLock.unlock()
    }

    private func ensureInitialScreenInfo() {
        stateLock.lock()
        let needInit = !screenInitialized || portraitW <= 0 || portraitH <= 0
        stateLock.unlock()
        if needInit {
            let (curW, curH, curScale) = Self.realLogicalScreenInfo()
            let orient = Self.deviceToInterfaceOrientation(XCUIDevice.shared.orientation) ?? UIInterfaceOrientation.portrait.rawValue
            updateScreenInfo(w: curW, h: curH, scale: curScale, interfaceOrient: orient)
        }
    }

    // 依据投屏端传入的实时画面逻辑宽高（或缓存状态）确定硬件竖屏尺寸与当前界面朝向，
    // 稳态竖屏/横屏点击均 0 次跨进程 XPC，彻底消除每拍 2 次 XCUIDevice.shared.orientation 阻塞。
    private func resolveTouchGeometry(hintW: Double?, hintH: Double?) -> (portraitW: Double, portraitH: Double, interfaceOrient: Int) {
        ensureInitialScreenInfo()
        let now = CFAbsoluteTimeGetCurrent()

        stateLock.lock()
        let pw = portraitW
        let ph = portraitH
        let cachedIO = cachedInterfaceOrient
        let lastAt = lastOrientCheckAt
        stateLock.unlock()

        if let hw = hintW, let hh = hintH, hw > 0, hh > 0 {
            let wantLandscape = hw > hh
            if !wantLandscape {
                // 竖屏画面：iPhone 直接返回 portrait（若 iPad 已缓存 portraitUpsideDown 则保留），免疫侧握竖屏 App。
                let io = (UIDevice.current.userInterfaceIdiom == .pad && cachedIO == UIInterfaceOrientation.portraitUpsideDown.rawValue)
                    ? cachedIO
                    : UIInterfaceOrientation.portrait.rawValue
                if io != cachedIO {
                    stateLock.lock()
                    cachedInterfaceOrient = io
                    screenW = pw
                    screenH = ph
                    stateLock.unlock()
                }
                return (pw, ph, io)
            }
            let cachedIsLandscape = (cachedIO == UIInterfaceOrientation.landscapeLeft.rawValue || cachedIO == UIInterfaceOrientation.landscapeRight.rawValue)
            if cachedIsLandscape && (now - lastAt) < 2.0 {
                return (pw, ph, cachedIO)
            }
            let freshIO = Self.queryForegroundInterfaceOrientation(wantLandscape: true)
            stateLock.lock()
            cachedInterfaceOrient = freshIO
            lastOrientCheckAt = now
            screenW = ph
            screenH = pw
            stateLock.unlock()
            return (pw, ph, freshIO)
        }

        // 未提供画面尺寸（如 CLI 独立指令）：仅在缓存超过 1.5s 时低频刷新一次朝向。
        if (now - lastAt) >= 1.5 {
            let freshIO = Self.queryForegroundInterfaceOrientation(wantLandscape: nil)
            let isLand = (freshIO == UIInterfaceOrientation.landscapeLeft.rawValue || freshIO == UIInterfaceOrientation.landscapeRight.rawValue)
            stateLock.lock()
            cachedInterfaceOrient = freshIO
            lastOrientCheckAt = now
            screenW = isLand ? ph : pw
            screenH = isLand ? pw : ph
            stateLock.unlock()
            return (pw, ph, freshIO)
        }
        return (pw, ph, cachedIO)
    }

    override func setUpWithError() throws {
        continueAfterFailure = true
    }

    func testRunServer() throws {
        let env = ProcessInfo.processInfo.environment
        expectedToken = env["POSSE_RUNNER_TOKEN"] ?? ""
        let requestedPort = UInt16(env["POSSE_RUNNER_PORT"] ?? "0") ?? 0

        ensureInitialScreenInfo()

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
        if let tcpOpts = params.defaultProtocolStack.transportProtocol as? NWProtocolTCP.Options {
            // 长连接交互小包禁用 Nagle，避免与 Delayed ACK 叠加触发 40ms 延迟毛刺。
            tcpOpts.noDelay = true
        }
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
        let st = ConnState()
        registerConn(conn, state: st)
        conn.stateUpdateHandler = { [weak self] state in
            switch state {
            case .failed, .cancelled:
                self?.unregisterConn(conn)
            default:
                break
            }
        }
        conn.start(queue: controlQueue)
        armIdleTimer(conn: conn, state: st)
        processOrReceive(conn: conn, state: st, buffer: Data())
    }

    private func armIdleTimer(conn: NWConnection, state: ConnState) {
        state.armTimer(queue: controlQueue, timeoutSec: Self.idleConnTimeoutSec) { [weak self, weak conn, weak state] in
            state?.closeAndCancelTimer()
            guard let conn = conn else { return }
            self?.unregisterConn(conn)
            conn.cancel()
        }
    }

    // 先检查已有 buffer（含 Keep-Alive leftover）是否已构成完整请求，仅在字节不足时才调用 conn.receive，防止粘包死锁。
    private func processOrReceive(conn: NWConnection, state: ConnState, buffer: Data) {
        if buffer.count > Self.maxRequestBytes {
            state.closeAndCancelTimer()
            sendJSON(conn, state: state, status: 413, obj: ["ok": false, "error": "request too large"], keepAlive: false, leftover: Data())
            return
        }
        let sep = Data("\r\n\r\n".utf8)
        if let headerRange = buffer.range(of: sep) {
            let headerData = buffer[..<headerRange.lowerBound]
            let bodyStart = headerRange.upperBound
            guard let headerText = String(data: headerData, encoding: .utf8) else {
                state.closeAndCancelTimer()
                conn.cancel()
                return
            }
            let lines = headerText.components(separatedBy: "\r\n")
            guard let reqLine = lines.first else {
                state.closeAndCancelTimer()
                conn.cancel()
                return
            }
            let reqParts = reqLine.split(separator: " ")
            let isHTTP10 = reqParts.count >= 3 && reqParts[2].uppercased().hasPrefix("HTTP/1.0")
            var keepAlive = !isHTTP10
            var contentLength = 0
            var hasTransferEncoding = false
            for line in lines.dropFirst() {
                if let idx = line.firstIndex(of: ":") {
                    let k = line[..<idx].trimmingCharacters(in: .whitespaces).lowercased()
                    let v = line[line.index(after: idx)...].trimmingCharacters(in: .whitespaces)
                    if k == "content-length" {
                        guard let parsed = Int(v), parsed >= 0 else {
                            state.closeAndCancelTimer()
                            sendJSON(conn, state: state, status: 400, obj: ["ok": false, "error": "invalid content-length"], keepAlive: false, leftover: Data())
                            return
                        }
                        contentLength = parsed
                    } else if k == "transfer-encoding" {
                        hasTransferEncoding = true
                    } else if k == "connection" {
                        let lowV = v.lowercased()
                        if lowV.contains("close") {
                            keepAlive = false
                        } else if lowV.contains("keep-alive") {
                            keepAlive = true
                        }
                    }
                }
            }
            if hasTransferEncoding {
                state.closeAndCancelTimer()
                sendJSON(conn, state: state, status: 400, obj: ["ok": false, "error": "transfer-encoding not supported"], keepAlive: false, leftover: Data())
                return
            }
            if bodyStart + contentLength > Self.maxRequestBytes {
                state.closeAndCancelTimer()
                sendJSON(conn, state: state, status: 413, obj: ["ok": false, "error": "request too large"], keepAlive: false, leftover: Data())
                return
            }
            let haveBody = buffer.count - bodyStart
            if haveBody >= contentLength {
                let bodyEnd = bodyStart + contentLength
                let bodyData = Data(buffer[bodyStart..<bodyEnd])
                let leftover = bodyEnd < buffer.count ? Data(buffer[bodyEnd...]) : Data()
                // 完整请求已解析，立即摘除空闲定时器避免慢 /observe 或长按被超时误杀。
                state.cancelTimer()
                dispatchHTTPRequest(conn: conn, state: state, headerLines: lines, bodyData: bodyData, keepAlive: keepAlive, leftover: leftover)
                return
            }
        }

        conn.receive(minimumIncompleteLength: 1, maximumLength: 65536) { [weak self] data, _, isComplete, err in
            guard let self = self else {
                state.closeAndCancelTimer()
                conn.cancel()
                return
            }
            if err != nil {
                state.closeAndCancelTimer()
                conn.cancel()
                return
            }
            var acc = buffer
            if let chunk = data, !chunk.isEmpty {
                acc.append(chunk)
            }
            if acc.isEmpty && isComplete {
                // 客户端正常关闭空闲长连接。
                state.closeAndCancelTimer()
                conn.cancel()
                return
            }
            if isComplete {
                // 收到 EOF 时尝试处理已收齐的最后一条请求，若不完整则丢弃半包。
                let sep = Data("\r\n\r\n".utf8)
                if let headerRange = acc.range(of: sep) {
                    let bodyStart = headerRange.upperBound
                    if let headerText = String(data: acc[..<headerRange.lowerBound], encoding: .utf8) {
                        let lines = headerText.components(separatedBy: "\r\n")
                        var contentLength = 0
                        for line in lines.dropFirst() {
                            if let idx = line.firstIndex(of: ":") {
                                let k = line[..<idx].trimmingCharacters(in: .whitespaces).lowercased()
                                if k == "content-length", let parsed = Int(line[line.index(after: idx)...].trimmingCharacters(in: .whitespaces)), parsed >= 0 {
                                    contentLength = parsed
                                }
                            }
                        }
                        if acc.count - bodyStart >= contentLength {
                            let bodyData = Data(acc[bodyStart..<(bodyStart + contentLength)])
                            state.closeAndCancelTimer()
                            self.dispatchHTTPRequest(conn: conn, state: state, headerLines: lines, bodyData: bodyData, keepAlive: false, leftover: Data())
                            return
                        }
                    }
                }
                state.closeAndCancelTimer()
                conn.cancel()
                return
            }
            self.processOrReceive(conn: conn, state: state, buffer: acc)
        }
    }

    private func dispatchHTTPRequest(conn: NWConnection, state: ConnState, headerLines: [String], bodyData: Data, keepAlive: Bool, leftover: Data) {
        guard let reqLine = headerLines.first else {
            state.closeAndCancelTimer()
            conn.cancel()
            return
        }
        let parts = reqLine.split(separator: " ")
        guard parts.count >= 2 else {
            state.closeAndCancelTimer()
            conn.cancel()
            return
        }
        let method = String(parts[0])
        let target = String(parts[1])

        // 严格 fail-closed 常量时间校验 X-Posse-Token（未注入 Token 时一律拒绝且关闭连接）。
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
            sendJSON(conn, state: state, status: 401, obj: ["ok": false, "error": "unauthorized"], keepAlive: false, leftover: Data())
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
            sendJSON(conn, state: state, status: 200, obj: [
                "ok": true,
                "ready": !isShuttingDown(),
                "pid": ProcessInfo.processInfo.processIdentifier,
                "cancelEpoch": currentCancelEpoch(),
                "screen": ["w": sc.w, "h": sc.h, "scale": sc.scale]
            ], keepAlive: keepAlive && !isShuttingDown(), leftover: leftover)
            return
        case ("GET", "/locked"):
            sendJSON(conn, state: state, status: 200, obj: ["ok": true, "locked": !isProtectedDataAvailable()], keepAlive: keepAlive && !isShuttingDown(), leftover: leftover)
            return
        case ("POST", "/cancel"):
            let epoch = bumpCancelEpoch()
            sendJSON(conn, state: state, status: 200, obj: ["ok": true, "cancelEpoch": epoch], keepAlive: keepAlive && !isShuttingDown(), leftover: leftover)
            return
        case ("POST", "/shutdown"):
            beginShutdown(except: conn)
            sendJSON(conn, state: state, status: 200, obj: ["ok": true, "shuttingDown": true], keepAlive: false, leftover: Data())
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
            guard let self = self else {
                state.closeAndCancelTimer()
                conn.cancel()
                return
            }
            if self.isShuttingDown() || self.currentCancelEpoch() != reqEpoch {
                self.sendJSON(conn, state: state, status: 409, obj: [
                    "ok": false,
                    "canceled": true,
                    "error": "action canceled by user takeover"
                ], keepAlive: keepAlive && !self.isShuttingDown(), leftover: leftover)
                return
            }

            var status = 200
            var result: [String: Any] = ["ok": false, "error": "not found"]
            let hintW = Self.num(jsonBody["screenW"])
            let hintH = Self.num(jsonBody["screenH"])

            DispatchQueue.main.sync {
                switch (method, path) {
                case ("GET", "/observe"):
                    self.ensureInitialScreenInfo()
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
                    let g = self.resolveTouchGeometry(hintW: hintW, hintH: hintH)
                    result = InputSynthesizer.tap(x: x, y: y, doubleTap: isDouble, portraitW: g.portraitW, portraitH: g.portraitH, interfaceOrient: g.interfaceOrient)

                case ("POST", "/press"):
                    guard let x = Self.num(jsonBody["x"]), let y = Self.num(jsonBody["y"]) else {
                        status = 400
                        result = ["ok": false, "error": "x and y are required"]
                        return
                    }
                    let durationMs = Self.intNum(jsonBody["durationMs"]) ?? 650
                    let g = self.resolveTouchGeometry(hintW: hintW, hintH: hintH)
                    result = InputSynthesizer.press(x: x, y: y, durationMs: durationMs, portraitW: g.portraitW, portraitH: g.portraitH, interfaceOrient: g.interfaceOrient)

                case ("POST", "/swipe"):
                    guard let x1 = Self.num(jsonBody["x1"]), let y1 = Self.num(jsonBody["y1"]),
                          let x2 = Self.num(jsonBody["x2"]), let y2 = Self.num(jsonBody["y2"]) else {
                        status = 400
                        result = ["ok": false, "error": "x1, y1, x2, y2 are required"]
                        return
                    }
                    let durationMs = Self.intNum(jsonBody["durationMs"]) ?? 300
                    let g = self.resolveTouchGeometry(hintW: hintW, hintH: hintH)
                    result = InputSynthesizer.swipe(x1: x1, y1: y1, x2: x2, y2: y2, durationMs: durationMs, portraitW: g.portraitW, portraitH: g.portraitH, interfaceOrient: g.interfaceOrient)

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
                    let g = self.resolveTouchGeometry(hintW: hintW, hintH: hintH)
                    result = InputSynthesizer.dragPath(points: pts, portraitW: g.portraitW, portraitH: g.portraitH, interfaceOrient: g.interfaceOrient)

                case ("POST", "/pinch"):
                    guard let cx = Self.num(jsonBody["cx"]), let cy = Self.num(jsonBody["cy"]),
                          let scale = Self.num(jsonBody["scale"]) else {
                        status = 400
                        result = ["ok": false, "error": "cx, cy, scale are required"]
                        return
                    }
                    let durationMs = Self.intNum(jsonBody["durationMs"]) ?? 300
                    let g = self.resolveTouchGeometry(hintW: hintW, hintH: hintH)
                    result = InputSynthesizer.pinch(cx: cx, cy: cy, scale: scale, durationMs: durationMs, portraitW: g.portraitW, portraitH: g.portraitH, interfaceOrient: g.interfaceOrient)

                case ("POST", "/type"):
                    guard let text = jsonBody["text"] as? String else {
                        status = 400
                        result = ["ok": false, "error": "text is required"]
                        return
                    }
                    let fast = (jsonBody["fast"] as? Bool) ?? false
                    let clear = (jsonBody["clear"] as? Bool) ?? false
                    let enter = (jsonBody["enter"] as? Bool) ?? false
                    let x = Self.num(jsonBody["x"])
                    let y = Self.num(jsonBody["y"])
                    let bundle = jsonBody["bundle"] as? String
                    let g = self.resolveTouchGeometry(hintW: hintW, hintH: hintH)
                    if fast && !clear && !enter && x == nil && y == nil && (bundle == nil || bundle!.isEmpty) {
                        result = InputSynthesizer.typeTextFast(text: text, interfaceOrient: g.interfaceOrient)
                    } else {
                        result = InputSynthesizer.typeText(text: text, x: x, y: y, clear: clear, enter: enter, bundle: bundle, portraitW: g.portraitW, portraitH: g.portraitH, interfaceOrient: g.interfaceOrient)
                    }

                case ("POST", "/key"):
                    guard let key = jsonBody["key"] as? String, !key.isEmpty else {
                        status = 400
                        result = ["ok": false, "error": "key is required"]
                        return
                    }
                    let fast = (jsonBody["fast"] as? Bool) ?? false
                    let bundle = jsonBody["bundle"] as? String
                    let mods = jsonBody["mods"] as? [String] ?? []
                    if fast && (bundle == nil || bundle!.isEmpty) {
                        let g = self.resolveTouchGeometry(hintW: hintW, hintH: hintH)
                        result = InputSynthesizer.pressKeyFast(key: key, mods: mods, interfaceOrient: g.interfaceOrient)
                    } else {
                        result = InputSynthesizer.pressKey(key: key, bundle: bundle, mods: mods)
                    }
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
                    let geom = self.resolveTouchGeometry(hintW: Self.num(jsonBody["screenW"]), hintH: Self.num(jsonBody["screenH"]))
                    result = AlertHandler.handlePerform(x: x, y: y, action: action, value: value, bundle: bundle, portraitW: geom.portraitW, portraitH: geom.portraitH, interfaceOrient: geom.interfaceOrient)

                default:
                    status = 404
                    result = ["ok": false, "error": "not found"]
                }
            }
            let canKeep = keepAlive && !self.isShuttingDown() && status != 400 && status != 401 && status != 413
            self.sendJSON(conn, state: state, status: status, obj: result, keepAlive: canKeep, leftover: canKeep ? leftover : Data())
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

    private func sendJSON(_ conn: NWConnection, state: ConnState, status: Int, obj: [String: Any], keepAlive: Bool, leftover: Data) {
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
        let connHdr = keepAlive ? "keep-alive" : "close"
        let hdr = "HTTP/1.1 \(status) \(reason)\r\nContent-Type: application/json\r\nContent-Length: \(body.count)\r\nConnection: \(connHdr)\r\n\r\n"
        var resp = Data(hdr.utf8)
        resp.append(body)
        conn.send(content: resp, completion: .contentProcessed { [weak self] sendErr in
            guard let self = self, sendErr == nil, keepAlive, !self.isShuttingDown() else {
                state.closeAndCancelTimer()
                conn.cancel()
                return
            }
            self.armIdleTimer(conn: conn, state: state)
            self.processOrReceive(conn: conn, state: state, buffer: leftover)
        })
    }
}
