import XCTest
import UIKit
import Foundation

enum InputSynthesizer {
    struct PathPoint {
        let x: Double
        let y: Double
        let tMs: Int
    }

    // 单次触控手势硬上限 1500ms 与 24 点，防止异常事件长占主线程。
    private static let maxDurationMs = 1500
    private static let maxPathPoints = 24

    private static func coord(x: Double, y: Double) -> XCUICoordinate {
        let targetBundle = AXSnapshot.activeForegroundBundleID()
        let app = XCUIApplication(bundleIdentifier: targetBundle)
        return app.coordinate(withNormalizedOffset: CGVector(dx: 0, dy: 0))
            .withOffset(CGVector(dx: x, dy: y))
    }

    // XCTRunnerDaemonSession.synthesizeEvent:completion: 在现代 iOS 上会清空 XCSynthesizedEventRecord 的朝向字段，
    // 因此必须在客户端按当前 UIInterfaceOrientation 将界面逻辑坐标预先变换为硬件固定竖屏（Native Portrait）坐标。
    private static func toNativePortraitPoint(x: Double, y: Double, portraitW: Double, portraitH: Double, interfaceOrient: Int) -> CGPoint {
        let pw = portraitW > 0 ? portraitW : 393.0
        let ph = portraitH > 0 ? portraitH : 852.0
        switch interfaceOrient {
        case UIInterfaceOrientation.portraitUpsideDown.rawValue:
            return CGPoint(x: pw - x, y: ph - y)
        case UIInterfaceOrientation.landscapeRight.rawValue:
            return CGPoint(x: pw - y, y: x)
        case UIInterfaceOrientation.landscapeLeft.rawValue:
            return CGPoint(x: y, y: ph - x)
        default:
            return CGPoint(x: x, y: y)
        }
    }

    static func tap(x: Double, y: Double, doubleTap: Bool, portraitW: Double, portraitH: Double, interfaceOrient: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        // 单击用 1 条路径，双击遵循官方 _XCUIDoubleTapEvent 在同一 EventRecord 内挂两条独立路径，单次 XPC 完成。
        let paths: [[PathPoint]] = doubleTap
            ? [[PathPoint(x: x, y: y, tMs: 0)], [PathPoint(x: x, y: y, tMs: 85)]]
            : [[PathPoint(x: x, y: y, tMs: 0)]]
        if synthesizePaths(paths: paths, holdMs: 25, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient) {
            return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "synthesized"]
        }
        let pt = coord(x: x, y: y)
        if doubleTap {
            pt.doubleTap()
        } else {
            pt.tap()
        }
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "coordinate"]
    }

    static func press(x: Double, y: Double, durationMs: Int, portraitW: Double, portraitH: Double, interfaceOrient: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        let clampedMs = max(80, min(durationMs, maxDurationMs))
        let paths = [[PathPoint(x: x, y: y, tMs: 0)]]
        if synthesizePaths(paths: paths, holdMs: clampedMs, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient) {
            return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "synthesized"]
        }
        coord(x: x, y: y).press(forDuration: Double(clampedMs) / 1000.0)
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "coordinate"]
    }

    static func swipe(x1: Double, y1: Double, x2: Double, y2: Double, durationMs: Int, portraitW: Double, portraitH: Double, interfaceOrient: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        let clampedMs = max(60, min(durationMs, maxDurationMs))
        let steps = max(2, min(6, clampedMs / 25))
        var pts: [PathPoint] = []
        pts.reserveCapacity(steps + 1)
        for i in 0...steps {
            let frac = Double(i) / Double(steps)
            let px = x1 + (x2 - x1) * frac
            let py = y1 + (y2 - y1) * frac
            let tMs = Int(Double(clampedMs) * frac)
            pts.append(PathPoint(x: px, y: py, tMs: tMs))
        }
        if synthesizePaths(paths: [pts], holdMs: 0, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient) {
            return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "synthesized"]
        }
        let dist = hypot(x2 - x1, y2 - y1)
        let durSec = Double(clampedMs) / 1000.0
        let velocity = XCUIGestureVelocity(rawValue: CGFloat(max(80.0, min(4000.0, dist / max(0.05, durSec)))))
        let start = coord(x: x1, y: y1)
        let end = coord(x: x2, y: y2)
        start.press(forDuration: 0.02, thenDragTo: end, withVelocity: velocity, thenHoldForDuration: 0.0)
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "coordinate"]
    }

    static func dragPath(points: [PathPoint], portraitW: Double, portraitH: Double, interfaceOrient: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        // 服务端兜底抽稀至 <= 24 点并钳制总时长 <= 1500ms，闭合抬指保证绝不悬空。
        let normalized = normalizePathPoints(points)
        if synthesizePaths(paths: [normalized], holdMs: 0, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient) {
            return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "points": normalized.count, "method": "synthesized"]
        }
        let first = normalized.first!
        let last = normalized.last!
        coord(x: first.x, y: first.y).press(forDuration: 0.04, thenDragTo: coord(x: last.x, y: last.y))
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "points": normalized.count, "method": "coordinate"]
    }

    static func pinch(cx: Double, cy: Double, scale: Double, durationMs: Int, portraitW: Double, portraitH: Double, interfaceOrient: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        let clampedScale = max(0.2, min(scale, 5.0))
        let clampedMs = max(100, min(durationMs, maxDurationMs))
        let baseHalf: Double = clampedScale >= 1.0 ? 45.0 : 120.0
        let endHalf: Double = max(20.0, min(220.0, baseHalf * clampedScale))

        let p1 = [
            PathPoint(x: cx - baseHalf, y: cy, tMs: 0),
            PathPoint(x: cx - endHalf, y: cy, tMs: clampedMs)
        ]
        let p2 = [
            PathPoint(x: cx + baseHalf, y: cy, tMs: 0),
            PathPoint(x: cx + endHalf, y: cy, tMs: clampedMs)
        ]
        if synthesizePaths(paths: [p1, p2], holdMs: 0, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient) {
            return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "synthesized"]
        }
        let targetBundle = AXSnapshot.activeForegroundBundleID()
        let app = XCUIApplication(bundleIdentifier: targetBundle)
        app.pinch(withScale: CGFloat(clampedScale), velocity: clampedScale >= 1.0 ? 1.5 : -1.5)
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "fallback"]
    }

    // 桌面交互快速文本输入：直接构造 XCPointerEventPath.initForTextInput 跳过前台 App 查询与全树无障碍遍历；
    // 硬编码 shouldRedact=true 避免用户在投屏窗输入密码时明文进入 XCTest / xcodebuild 内存日志。
    static func typeTextFast(text: String, interfaceOrient: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        if text.isEmpty {
            return ["ok": true, "elapsedMs": 0, "method": "synthesized"]
        }
        if synthesizeTextInput(text: text, interfaceOrient: interfaceOrient) {
            return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "synthesized"]
        }
        return typeText(text: text, x: nil, y: nil, clear: false, enter: false, bundle: nil)
    }

    static func typeText(text: String, x: Double?, y: Double?, clear: Bool, enter: Bool, bundle: String?, portraitW: Double = 393, portraitH: Double = 852, interfaceOrient: Int = 1) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        let targetBundle = (bundle != nil && !(bundle!.isEmpty)) ? bundle! : AXSnapshot.activeForegroundBundleID()
        let app = XCUIApplication(bundleIdentifier: targetBundle)

        if let fx = x, let fy = y {
            _ = tap(x: fx, y: fy, doubleTap: false, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient)
            RunLoop.current.run(mode: .default, before: Date(timeIntervalSinceNow: 0.14))
            // 焦点二次核验：若首次点击后系统键盘尚未拉起，再点一次确认聚焦。
            if app.keyboards.count == 0 {
                _ = tap(x: fx, y: fy, doubleTap: false, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient)
                RunLoop.current.run(mode: .default, before: Date(timeIntervalSinceNow: 0.14))
            }
        }

        // 上报当前聚焦输入框是否为密码框，供 Go 端强制抑制后续 OCR 防止明文回显泄露。
        let focusedSecure = app.secureTextFields.matching(NSPredicate(format: "hasKeyboardFocus == YES")).firstMatch.exists

        if clear {
            let deleteSeq = String(repeating: XCUIKeyboardKey.delete.rawValue, count: 64)
            sendTextToFocused(app: app, text: deleteSeq)
        }
        if !text.isEmpty {
            sendTextToFocused(app: app, text: text)
        }
        if enter {
            sendTextToFocused(app: app, text: "\n")
        }
        return [
            "ok": true,
            "bundle": targetBundle,
            "keyboardVisible": app.keyboards.count > 0,
            "focusedSecure": focusedSecure,
            "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000)
        ]
    }

    private static func sendTextToFocused(app: XCUIApplication, text: String) {
        let focused = app.descendants(matching: .any).matching(NSPredicate(format: "hasKeyboardFocus == YES")).firstMatch
        if focused.exists {
            focused.typeText(text)
            return
        }
        app.typeText(text)
    }

    private static func sendKeyToFocused(app: XCUIApplication, key: String, flags: XCUIElement.KeyModifierFlags) {
        let focused = app.descendants(matching: .any).matching(NSPredicate(format: "hasKeyboardFocus == YES")).firstMatch
        if focused.exists {
            focused.typeKey(key, modifierFlags: flags)
            return
        }
        app.typeKey(key, modifierFlags: flags)
    }

    private static func parseModifierFlags(_ mods: [String]) -> XCUIElement.KeyModifierFlags {
        var flags: XCUIElement.KeyModifierFlags = []
        for raw in mods {
            switch raw.lowercased() {
            case "command", "cmd", "super", "meta":
                flags.insert(.command)
            case "shift":
                flags.insert(.shift)
            case "option", "alt":
                flags.insert(.option)
            case "control", "ctrl":
                flags.insert(.control)
            default:
                break
            }
        }
        return flags
    }

    // 返回 (映射后的键值, 是否为纯文本控制字符；方向键/Esc/Home/End 等特殊功能键必须走 typeKey 而非 typeText)。
    private static func resolveKeyMapping(key: String, flags: XCUIElement.KeyModifierFlags) -> (String, Bool)? {
        let low = key.lowercased()
        switch low {
        case "enter", "return":
            return flags.isEmpty ? ("\n", true) : (XCUIKeyboardKey.return.rawValue, false)
        case "backspace", "delete":
            return (XCUIKeyboardKey.delete.rawValue, flags.isEmpty)
        case "tab":
            return flags.isEmpty ? ("\t", true) : (XCUIKeyboardKey.tab.rawValue, false)
        case "space":
            return (" ", flags.isEmpty)
        case "escape", "esc":
            return (XCUIKeyboardKey.escape.rawValue, false)
        case "up":
            return (XCUIKeyboardKey.upArrow.rawValue, false)
        case "down":
            return (XCUIKeyboardKey.downArrow.rawValue, false)
        case "left":
            return (XCUIKeyboardKey.leftArrow.rawValue, false)
        case "right":
            return (XCUIKeyboardKey.rightArrow.rawValue, false)
        case "cursor_home":
            return (XCUIKeyboardKey.home.rawValue, false)
        case "end":
            return (XCUIKeyboardKey.end.rawValue, false)
        case "pageup":
            return (XCUIKeyboardKey.pageUp.rawValue, false)
        case "pagedown":
            return (XCUIKeyboardKey.pageDown.rawValue, false)
        default:
            if key.count == 1 {
                // typeKey(_:modifierFlags:) 要求未移位的小写按键名。
                return (flags.isEmpty ? key : low, flags.isEmpty)
            }
            return nil
        }
    }

    // 桌面交互快速按键：硬件键走 XCUIDevice，其余走 XCPointerEventPath.initForTextInput，免全树 AX 遍历。
    static func pressKeyFast(key: String, mods: [String], interfaceOrient: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        let low = key.lowercased()
        let flags = parseModifierFlags(mods)
        if flags.isEmpty {
            switch low {
            case "home":
                XCUIDevice.shared.press(.home)
                return ["ok": true, "key": "home"]
            case "volumeup", "volume_up":
                XCUIDevice.shared.press(.volumeUp)
                return ["ok": true, "key": "volumeUp"]
            case "volumedown", "volume_down":
                XCUIDevice.shared.press(.volumeDown)
                return ["ok": true, "key": "volumeDown"]
            default:
                break
            }
        }
        guard let (seq, isPlainText) = resolveKeyMapping(key: key, flags: flags) else {
            return ["ok": false, "error": "unsupported key \(key)"]
        }
        let ok: Bool
        if isPlainText {
            ok = synthesizeTextInput(text: seq, interfaceOrient: interfaceOrient)
        } else {
            ok = synthesizeKeyInput(key: seq, modifiers: flags.rawValue, interfaceOrient: interfaceOrient)
        }
        if ok {
            return ["ok": true, "key": key, "mods": mods, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "synthesized"]
        }
        return pressKey(key: key, bundle: nil, mods: mods)
    }

    static func pressKey(key: String, bundle: String?, mods: [String] = []) -> [String: Any] {
        let low = key.lowercased()
        let flags = parseModifierFlags(mods)
        if flags.isEmpty {
            switch low {
            case "home":
                XCUIDevice.shared.press(.home)
                return ["ok": true, "key": "home"]
            case "volumeup", "volume_up":
                XCUIDevice.shared.press(.volumeUp)
                return ["ok": true, "key": "volumeUp"]
            case "volumedown", "volume_down":
                XCUIDevice.shared.press(.volumeDown)
                return ["ok": true, "key": "volumeDown"]
            default:
                break
            }
        }
        guard let (seq, isPlainText) = resolveKeyMapping(key: key, flags: flags) else {
            return ["ok": false, "error": "unsupported key \(key)"]
        }
        let targetBundle = (bundle != nil && !(bundle!.isEmpty)) ? bundle! : AXSnapshot.activeForegroundBundleID()
        let app = XCUIApplication(bundleIdentifier: targetBundle)
        if isPlainText {
            sendTextToFocused(app: app, text: seq)
        } else {
            sendKeyToFocused(app: app, key: seq, flags: flags)
        }
        return ["ok": true, "key": key, "mods": mods]
    }

    private static func normalizePathPoints(_ pts: [PathPoint]) -> [PathPoint] {
        guard pts.count >= 2 else { return pts }
        var sampled = pts
        if pts.count > maxPathPoints {
            sampled = []
            sampled.reserveCapacity(maxPathPoints)
            let last = pts.count - 1
            for i in 0..<maxPathPoints {
                sampled.append(pts[i * last / (maxPathPoints - 1)])
            }
        }
        let baseT = sampled.first!.tMs
        let rawSpan = max(40, sampled.last!.tMs - baseT)
        let targetSpan = min(rawSpan, maxDurationMs - 20)
        let scale = Double(targetSpan) / Double(rawSpan)
        var out: [PathPoint] = []
        out.reserveCapacity(sampled.count)
        for (idx, p) in sampled.enumerated() {
            let rel = max(0, p.tMs - baseT)
            var t = idx == 0 ? 0 : Int(Double(rel) * scale)
            if idx > 0 && t <= out[idx - 1].tMs {
                t = out[idx - 1].tMs + 6
            }
            t = min(t, maxDurationMs - 10)
            out.append(PathPoint(x: p.x, y: p.y, tMs: t))
        }
        return out
    }

    // 构造 XCSynthesizedEventRecord 经 XCTRunnerDaemonSession.synthesizeEvent:completion: 注入。
    // 严格使用 UnsafeMutableRawPointer 遵守 ObjC init 的 ns_consumes_self / ns_returns_retained 契约，避免双重释放。
    private static func makeEventRecord(interfaceOrient: Int) -> NSObject? {
        guard let recCls = NSClassFromString("XCSynthesizedEventRecord") as? NSObject.Type else {
            return nil
        }
        let allocSel = NSSelectorFromString("alloc")
        let initRecSel = NSSelectorFromString("initWithName:interfaceOrientation:")
        guard recCls.instancesRespond(to: initRecSel),
              let recAllocUnmanaged = recCls.perform(allocSel) else {
            return nil
        }
        typealias InitRecFn = @convention(c) (UnsafeMutableRawPointer, Selector, NSString, Int) -> UnsafeMutableRawPointer?
        let initRecIMP = recCls.instanceMethod(for: initRecSel)
        let initRecFn = unsafeBitCast(initRecIMP, to: InitRecFn.self)
        guard let recPtr = initRecFn(recAllocUnmanaged.toOpaque(), initRecSel, "PosseGesture" as NSString, interfaceOrient) else {
            return nil
        }
        return Unmanaged<NSObject>.fromOpaque(recPtr).takeRetainedValue()
    }

    private static func synthesizeEventRecord(_ record: NSObject) -> Bool {
        guard let sessCls = NSClassFromString("XCTRunnerDaemonSession") as? NSObject.Type else {
            return false
        }
        let sharedSessSel = NSSelectorFromString("sharedSession")
        let synthSel = NSSelectorFromString("synthesizeEvent:completion:")
        guard sessCls.responds(to: sharedSessSel),
              let daemonSess = sessCls.perform(sharedSessSel)?.takeUnretainedValue() as? NSObject,
              daemonSess.responds(to: synthSel) else {
            return false
        }

        // XCTRunnerDaemonSession.synthesizeEvent:completion: 的 ObjC 回调签名实际为双参 (BOOL success, NSError *error)；
        // 使用堆分配状态盒与 CFRunLoopPerformBlock + CFRunLoopWakeUp 实现零丢唤醒、零轮询延迟等待。
        final class SynthState {
            let sem = DispatchSemaphore(value: 0)
            var ok = false
        }
        let state = SynthState()
        let mainRL = CFRunLoopGetMain()
        let completion: @convention(block) (ObjCBool, NSError?) -> Void = { success, err in
            state.ok = success.boolValue && (err == nil)
            state.sem.signal()
            if let rl = mainRL {
                CFRunLoopPerformBlock(rl, CFRunLoopMode.defaultMode.rawValue) {}
                CFRunLoopWakeUp(rl)
            }
        }
        typealias SynthFn = @convention(c) (AnyObject, Selector, AnyObject, AnyObject) -> Void
        let synthIMP = daemonSess.method(for: synthSel)
        let synthFn = unsafeBitCast(synthIMP, to: SynthFn.self)
        synthFn(daemonSess, synthSel, record, completion as AnyObject)
        let deadline = CFAbsoluteTimeGetCurrent() + 2.5
        while CFAbsoluteTimeGetCurrent() < deadline {
            if state.sem.wait(timeout: .now()) == .success {
                return state.ok
            }
            RunLoop.current.run(mode: .default, before: Date(timeIntervalSinceNow: 0.05))
        }
        return false
    }

    private static func synthesizePaths(paths: [[PathPoint]], holdMs: Int, portraitW: Double, portraitH: Double, interfaceOrient: Int) -> Bool {
        guard !paths.isEmpty,
              let pathCls = NSClassFromString("XCPointerEventPath") as? NSObject.Type,
              let record = makeEventRecord(interfaceOrient: interfaceOrient) else {
            return false
        }

        let allocSel = NSSelectorFromString("alloc")
        let initTouchSel = NSSelectorFromString("initForTouchAtPoint:offset:")
        let moveSel = NSSelectorFromString("moveToPoint:atOffset:")
        let liftSel = NSSelectorFromString("liftUpAtOffset:")
        let addPathSel = NSSelectorFromString("addPointerEventPath:")

        guard pathCls.instancesRespond(to: initTouchSel),
              pathCls.instancesRespond(to: moveSel),
              pathCls.instancesRespond(to: liftSel),
              record.responds(to: addPathSel) else {
            return false
        }

        typealias InitTouchFn = @convention(c) (UnsafeMutableRawPointer, Selector, CGPoint, Double) -> UnsafeMutableRawPointer?
        typealias MoveFn = @convention(c) (AnyObject, Selector, CGPoint, Double) -> Void
        typealias LiftFn = @convention(c) (AnyObject, Selector, Double) -> Void

        let initTouchFn = unsafeBitCast(pathCls.instanceMethod(for: initTouchSel), to: InitTouchFn.self)
        let moveFn = unsafeBitCast(pathCls.instanceMethod(for: moveSel), to: MoveFn.self)
        let liftFn = unsafeBitCast(pathCls.instanceMethod(for: liftSel), to: LiftFn.self)

        for pts in paths {
            guard let first = pts.first,
                  let pathAllocUnmanaged = pathCls.perform(allocSel) else {
                return false
            }
            let firstPt = toNativePortraitPoint(x: first.x, y: first.y, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient)
            let startOff = Double(max(0, first.tMs)) / 1000.0
            guard let pathPtr = initTouchFn(pathAllocUnmanaged.toOpaque(), initTouchSel, firstPt, startOff) else {
                return false
            }
            let pointerPath = Unmanaged<NSObject>.fromOpaque(pathPtr).takeRetainedValue()
            var lastOffset = startOff
            for p in pts.dropFirst() {
                let pt = toNativePortraitPoint(x: p.x, y: p.y, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient)
                let off = min(1.49, max(lastOffset + 0.006, Double(p.tMs) / 1000.0))
                moveFn(pointerPath, moveSel, pt, off)
                lastOffset = off
            }
            let minHold = holdMs > 0 ? Double(holdMs) / 1000.0 : 0.01
            let liftOff = min(1.5, lastOffset + minHold)
            liftFn(pointerPath, liftSel, liftOff)
            _ = record.perform(addPathSel, with: pointerPath)
        }

        return synthesizeEventRecord(record)
    }

    private static func synthesizeTextInput(text: String, interfaceOrient: Int) -> Bool {
        guard let pathCls = NSClassFromString("XCPointerEventPath") as? NSObject.Type,
              let record = makeEventRecord(interfaceOrient: interfaceOrient) else {
            return false
        }
        let allocSel = NSSelectorFromString("alloc")
        let initTextSel = NSSelectorFromString("initForTextInput")
        let typeTextSel = NSSelectorFromString("typeText:atOffset:typingSpeed:shouldRedact:")
        let addPathSel = NSSelectorFromString("addPointerEventPath:")

        guard pathCls.instancesRespond(to: initTextSel),
              pathCls.instancesRespond(to: typeTextSel),
              record.responds(to: addPathSel),
              let pathAllocUnmanaged = pathCls.perform(allocSel) else {
            return false
        }
        typealias InitTextFn = @convention(c) (UnsafeMutableRawPointer, Selector) -> UnsafeMutableRawPointer?
        typealias TypeTextFn = @convention(c) (AnyObject, Selector, NSString, Double, UInt, ObjCBool) -> Void

        let initTextFn = unsafeBitCast(pathCls.instanceMethod(for: initTextSel), to: InitTextFn.self)
        let typeTextFn = unsafeBitCast(pathCls.instanceMethod(for: typeTextSel), to: TypeTextFn.self)

        guard let pathPtr = initTextFn(pathAllocUnmanaged.toOpaque(), initTextSel) else {
            return false
        }
        let pointerPath = Unmanaged<NSObject>.fromOpaque(pathPtr).takeRetainedValue()
        // 强制 shouldRedact = true 防止明文密码进入 XCTest 活动日志与 xcodebuild 输出缓冲。
        typeTextFn(pointerPath, typeTextSel, text as NSString, 0.0, 60, ObjCBool(true))
        _ = record.perform(addPathSel, with: pointerPath)
        return synthesizeEventRecord(record)
    }

    private static func synthesizeKeyInput(key: String, modifiers: UInt, interfaceOrient: Int) -> Bool {
        guard let pathCls = NSClassFromString("XCPointerEventPath") as? NSObject.Type,
              let record = makeEventRecord(interfaceOrient: interfaceOrient) else {
            return false
        }
        let allocSel = NSSelectorFromString("alloc")
        let initTextSel = NSSelectorFromString("initForTextInput")
        let typeKeySel = NSSelectorFromString("typeKey:modifiers:atOffset:")
        let addPathSel = NSSelectorFromString("addPointerEventPath:")

        guard pathCls.instancesRespond(to: initTextSel),
              pathCls.instancesRespond(to: typeKeySel),
              record.responds(to: addPathSel),
              let pathAllocUnmanaged = pathCls.perform(allocSel) else {
            return false
        }
        typealias InitTextFn = @convention(c) (UnsafeMutableRawPointer, Selector) -> UnsafeMutableRawPointer?
        typealias TypeKeyFn = @convention(c) (AnyObject, Selector, NSString, UInt, Double) -> Void

        let initTextFn = unsafeBitCast(pathCls.instanceMethod(for: initTextSel), to: InitTextFn.self)
        let typeKeyFn = unsafeBitCast(pathCls.instanceMethod(for: typeKeySel), to: TypeKeyFn.self)

        guard let pathPtr = initTextFn(pathAllocUnmanaged.toOpaque(), initTextSel) else {
            return false
        }
        let pointerPath = Unmanaged<NSObject>.fromOpaque(pathPtr).takeRetainedValue()
        typeKeyFn(pointerPath, typeKeySel, key as NSString, modifiers, 0.0)
        _ = record.perform(addPathSel, with: pointerPath)
        return synthesizeEventRecord(record)
    }
}
