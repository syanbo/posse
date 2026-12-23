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

    private static func currentInterfaceOrientationRaw() -> Int {
        switch XCUIDevice.shared.orientation {
        case .landscapeLeft: return Int(UIInterfaceOrientation.landscapeRight.rawValue)
        case .landscapeRight: return Int(UIInterfaceOrientation.landscapeLeft.rawValue)
        case .portraitUpsideDown: return Int(UIInterfaceOrientation.portraitUpsideDown.rawValue)
        default: return Int(UIInterfaceOrientation.portrait.rawValue)
        }
    }

    static func tap(x: Double, y: Double, doubleTap: Bool) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        let pt = coord(x: x, y: y)
        if doubleTap {
            pt.doubleTap()
        } else {
            pt.tap()
        }
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "coordinate"]
    }

    static func press(x: Double, y: Double, durationMs: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        let clampedMs = max(80, min(durationMs, maxDurationMs))
        coord(x: x, y: y).press(forDuration: Double(clampedMs) / 1000.0)
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "coordinate"]
    }

    static func swipe(x1: Double, y1: Double, x2: Double, y2: Double, durationMs: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        let clampedMs = max(60, min(durationMs, maxDurationMs))
        let dist = hypot(x2 - x1, y2 - y1)
        let durSec = Double(clampedMs) / 1000.0
        let velocity = XCUIGestureVelocity(rawValue: CGFloat(max(80.0, min(4000.0, dist / max(0.05, durSec)))))
        let start = coord(x: x1, y: y1)
        let end = coord(x: x2, y: y2)
        start.press(forDuration: 0.02, thenDragTo: end, withVelocity: velocity, thenHoldForDuration: 0.0)
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "coordinate"]
    }

    static func dragPath(points: [PathPoint]) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        // 服务端兜底抽稀至 <= 24 点并钳制总时长 <= 1500ms，闭合抬指保证绝不悬空。
        let normalized = normalizePathPoints(points)
        if synthesizeSinglePath(points: normalized) {
            return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "points": normalized.count, "method": "synthesized"]
        }
        let first = normalized.first!
        let last = normalized.last!
        coord(x: first.x, y: first.y).press(forDuration: 0.04, thenDragTo: coord(x: last.x, y: last.y))
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "points": normalized.count, "method": "coordinate"]
    }

    static func pinch(cx: Double, cy: Double, scale: Double, durationMs: Int) -> [String: Any] {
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
        if synthesizePaths(paths: [p1, p2]) {
            return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "synthesized"]
        }
        let targetBundle = AXSnapshot.activeForegroundBundleID()
        let app = XCUIApplication(bundleIdentifier: targetBundle)
        app.pinch(withScale: CGFloat(clampedScale), velocity: clampedScale >= 1.0 ? 1.5 : -1.5)
        return ["ok": true, "elapsedMs": Int((CFAbsoluteTimeGetCurrent() - t0) * 1000), "method": "fallback"]
    }

    static func typeText(text: String, x: Double?, y: Double?, clear: Bool, enter: Bool, bundle: String?) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        let targetBundle = (bundle != nil && !(bundle!.isEmpty)) ? bundle! : AXSnapshot.activeForegroundBundleID()
        let app = XCUIApplication(bundleIdentifier: targetBundle)

        if let fx = x, let fy = y {
            _ = tap(x: fx, y: fy, doubleTap: false)
            RunLoop.current.run(mode: .default, before: Date(timeIntervalSinceNow: 0.14))
            // 焦点二次核验：若首次点击后系统键盘尚未拉起，再点一次确认聚焦。
            if app.keyboards.count == 0 {
                _ = tap(x: fx, y: fy, doubleTap: false)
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
        let seq: String
        switch low {
        case "enter", "return": seq = flags.isEmpty ? "\n" : XCUIKeyboardKey.return.rawValue
        case "backspace", "delete": seq = XCUIKeyboardKey.delete.rawValue
        case "tab": seq = flags.isEmpty ? "\t" : XCUIKeyboardKey.tab.rawValue
        case "space": seq = " "
        case "escape", "esc": seq = XCUIKeyboardKey.escape.rawValue
        case "up": seq = XCUIKeyboardKey.upArrow.rawValue
        case "down": seq = XCUIKeyboardKey.downArrow.rawValue
        case "left": seq = XCUIKeyboardKey.leftArrow.rawValue
        case "right": seq = XCUIKeyboardKey.rightArrow.rawValue
        case "cursor_home": seq = XCUIKeyboardKey.home.rawValue
        case "end": seq = XCUIKeyboardKey.end.rawValue
        case "pageup": seq = XCUIKeyboardKey.pageUp.rawValue
        case "pagedown": seq = XCUIKeyboardKey.pageDown.rawValue
        default:
            if key.count == 1 {
                // typeKey(_:modifierFlags:) 要求未移位的小写按键名。
                seq = flags.isEmpty ? key : low
            } else {
                return ["ok": false, "error": "unsupported key \(key)"]
            }
        }
        let targetBundle = (bundle != nil && !(bundle!.isEmpty)) ? bundle! : AXSnapshot.activeForegroundBundleID()
        let app = XCUIApplication(bundleIdentifier: targetBundle)
        if flags.isEmpty {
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
                t = out[idx - 1].tMs + 8
            }
            t = min(t, maxDurationMs - 10)
            out.append(PathPoint(x: p.x, y: p.y, tMs: t))
        }
        return out
    }

    private static func synthesizeSinglePath(points: [PathPoint]) -> Bool {
        return synthesizePaths(paths: [points])
    }

    // 通过 UnsafeMutableRawPointer 严格遵守 ObjC init 的 ns_consumes_self / ns_returns_retained 契约，避免双重释放。
    private static func synthesizePaths(paths: [[PathPoint]]) -> Bool {
        guard !paths.isEmpty,
              let pathCls = NSClassFromString("XCPointerEventPath") as? NSObject.Type,
              let recCls = NSClassFromString("XCSynthesizedEventRecord") as? NSObject.Type,
              let sessCls = NSClassFromString("XCTRunnerDaemonSession") as? NSObject.Type else {
            return false
        }

        let sharedSessSel = NSSelectorFromString("sharedSession")
        guard sessCls.responds(to: sharedSessSel),
              let daemonSess = sessCls.perform(sharedSessSel)?.takeUnretainedValue() as? NSObject else {
            return false
        }

        let initTouchSel = NSSelectorFromString("initForTouchAtPoint:offset:")
        let moveSel = NSSelectorFromString("moveToPoint:atOffset:")
        let liftSel = NSSelectorFromString("liftUpAtOffset:")
        let initRecSel = NSSelectorFromString("initWithName:interfaceOrientation:")
        let addPathSel = NSSelectorFromString("addPointerEventPath:")
        let allocSel = NSSelectorFromString("alloc")

        guard pathCls.instancesRespond(to: initTouchSel),
              pathCls.instancesRespond(to: moveSel),
              pathCls.instancesRespond(to: liftSel),
              recCls.instancesRespond(to: initRecSel),
              recCls.instancesRespond(to: addPathSel) else {
            return false
        }

        typealias InitTouchFn = @convention(c) (UnsafeMutableRawPointer, Selector, CGPoint, Double) -> UnsafeMutableRawPointer?
        typealias MoveFn = @convention(c) (AnyObject, Selector, CGPoint, Double) -> Void
        typealias LiftFn = @convention(c) (AnyObject, Selector, Double) -> Void
        typealias InitRecFn = @convention(c) (UnsafeMutableRawPointer, Selector, NSString, Int) -> UnsafeMutableRawPointer?

        let orientRaw = currentInterfaceOrientationRaw()
        guard let recAllocUnmanaged = recCls.perform(allocSel) else { return false }
        let recAllocPtr = recAllocUnmanaged.toOpaque()
        let initRecIMP = recCls.instanceMethod(for: initRecSel)
        let initRecFn = unsafeBitCast(initRecIMP, to: InitRecFn.self)
        guard let recPtr = initRecFn(recAllocPtr, initRecSel, "PosseGesture" as NSString, orientRaw) else {
            return false
        }
        let record = Unmanaged<NSObject>.fromOpaque(recPtr).takeRetainedValue()

        let initTouchIMP = pathCls.instanceMethod(for: initTouchSel)
        let moveIMP = pathCls.instanceMethod(for: moveSel)
        let liftIMP = pathCls.instanceMethod(for: liftSel)
        let initTouchFn = unsafeBitCast(initTouchIMP, to: InitTouchFn.self)
        let moveFn = unsafeBitCast(moveIMP, to: MoveFn.self)
        let liftFn = unsafeBitCast(liftIMP, to: LiftFn.self)

        for pts in paths {
            guard let first = pts.first,
                  let pathAllocUnmanaged = pathCls.perform(allocSel) else {
                return false
            }
            let pathAllocPtr = pathAllocUnmanaged.toOpaque()
            guard let pathPtr = initTouchFn(pathAllocPtr, initTouchSel, CGPoint(x: first.x, y: first.y), Double(first.tMs) / 1000.0) else {
                return false
            }
            let pointerPath = Unmanaged<NSObject>.fromOpaque(pathPtr).takeRetainedValue()
            var lastOffset = Double(first.tMs) / 1000.0
            for p in pts.dropFirst() {
                let off = min(1.49, max(lastOffset + 0.008, Double(p.tMs) / 1000.0))
                moveFn(pointerPath, moveSel, CGPoint(x: p.x, y: p.y), off)
                lastOffset = off
            }
            let liftOff = min(1.5, max(lastOffset + 0.01, 0.02))
            liftFn(pointerPath, liftSel, liftOff)
            _ = record.perform(addPathSel, with: pointerPath)
        }

        let synthSel = NSSelectorFromString("synthesizeEvent:completion:")
        if daemonSess.responds(to: synthSel) {
            // XCTRunnerDaemonSession.synthesizeEvent:completion: 的 ObjC 回调签名实际为双参 (BOOL success, NSError *error)；
            // 必须使用堆分配状态盒与独立存储的 @convention(block) 闭包（传作 AnyObject），避免非逃逸 SIGTRAP 与把 BOOL=0x1 误作 NSError* 崩溃。
            final class SynthState {
                let sem = DispatchSemaphore(value: 0)
                var ok = false
            }
            let state = SynthState()
            let completion: @convention(block) (ObjCBool, NSError?) -> Void = { success, err in
                state.ok = success.boolValue && (err == nil)
                state.sem.signal()
            }
            typealias SynthFn = @convention(c) (AnyObject, Selector, AnyObject, AnyObject) -> Void
            let synthIMP = daemonSess.method(for: synthSel)
            let synthFn = unsafeBitCast(synthIMP, to: SynthFn.self)
            synthFn(daemonSess, synthSel, record, completion as AnyObject)
            let deadline = CFAbsoluteTimeGetCurrent() + 2.5
            var signaled = false
            while CFAbsoluteTimeGetCurrent() < deadline {
                if state.sem.wait(timeout: .now()) == .success {
                    signaled = true
                    break
                }
                RunLoop.current.run(mode: .default, before: Date(timeIntervalSinceNow: 0.01))
            }
            return signaled && state.ok
        }
        return false
    }
}
