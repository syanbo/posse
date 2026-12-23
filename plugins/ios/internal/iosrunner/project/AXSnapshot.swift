import XCTest
import UIKit
import Foundation

enum AXSnapshot {
    private static let springboardBundle = "com.apple.springboard"

    private static func isUserForegroundCandidate(_ bid: String) -> Bool {
        let selfBid = Bundle.main.bundleIdentifier ?? ""
        return !bid.isEmpty && bid != springboardBundle && bid != selfBid && !bid.hasSuffix(".xctrunner")
    }

    // 探测当前真实处于 runningForeground 的前台 App；均未命中时安全回退至 SpringBoard。
    static func activeForegroundBundleID() -> String {
        if let cls = NSClassFromString("XCAXClient_iOS") as? NSObject.Type {
            let sharedSel = NSSelectorFromString("sharedClient")
            if cls.responds(to: sharedSel),
               let client = cls.perform(sharedSel)?.takeUnretainedValue() as? NSObject {
                let activeSel = NSSelectorFromString("activeApplications")
                if client.responds(to: activeSel),
                   let rawApps = client.perform(activeSel)?.takeUnretainedValue() as? [AnyObject] {
                    let bundleSel = NSSelectorFromString("bundleIdentifier")
                    for elem in rawApps {
                        if let obj = elem as? NSObject, obj.responds(to: bundleSel),
                           let bid = obj.perform(bundleSel)?.takeUnretainedValue() as? String,
                           isUserForegroundCandidate(bid),
                           XCUIApplication(bundleIdentifier: bid).state == .runningForeground {
                            return bid
                        }
                    }
                }
            }
        }
        let sb = XCUIApplication(bundleIdentifier: springboardBundle)
        if let sbSnap = try? sb.snapshot(), let fg = extractForegroundBundle(from: sbSnap) {
            return fg
        }
        return springboardBundle
    }

    static func orientationName(_ o: UIDeviceOrientation) -> String {
        switch o {
        case .landscapeLeft: return "landscapeLeft"
        case .landscapeRight: return "landscapeRight"
        case .portraitUpsideDown: return "portraitUpsideDown"
        default: return "portrait"
        }
    }

    // 同时检查软键盘焦点（hasKeyboardFocus）与 UIFocusSystem 焦点（hasFocus），避免 iPhone 触屏密码框漏检。
    static func hasEffectiveFocus(_ s: XCUIElementSnapshot) -> Bool {
        if s.hasFocus {
            return true
        }
        let sel = NSSelectorFromString("hasKeyboardFocus")
        if let obj = s as? NSObject, obj.responds(to: sel) {
            typealias BoolGetter = @convention(c) (AnyObject, Selector) -> ObjCBool
            let imp = obj.method(for: sel)
            let fn = unsafeBitCast(imp, to: BoolGetter.self)
            if fn(obj, sel).boolValue {
                return true
            }
        }
        return false
    }

    static func capture(bundle: String?, maxDepth: Int, maxNodes: Int) -> [String: Any] {
        let t0 = CFAbsoluteTimeGetCurrent()
        var targetBundle = (bundle != nil && !(bundle!.isEmpty)) ? bundle! : activeForegroundBundleID()
        let clampedDepth = max(4, min(maxDepth, 32))
        let clampedNodes = max(50, min(maxNodes, 800))

        var app = XCUIApplication(bundleIdentifier: targetBundle)
        var snap: XCUIElementSnapshot?
        var snapErr: Error?
        var partial = false

        // 优先取完整快照；遇到超时或大树异常时标记 partial 降级。
        do {
            snap = try app.snapshot()
        } catch {
            snapErr = error
        }
        // 未显式指定 bundle 且命中 SpringBoard 时，遍历所有 scene card 查找真正处于 runningForeground 的前台 App。
        if (bundle == nil || bundle!.isEmpty), targetBundle == springboardBundle, let sbSnap = snap {
            if let fgBundle = extractForegroundBundle(from: sbSnap) {
                let fgApp = XCUIApplication(bundleIdentifier: fgBundle)
                if let fgSnap = try? fgApp.snapshot() {
                    targetBundle = fgBundle
                    app = fgApp
                    snap = fgSnap
                }
            }
        }
        if snap == nil && targetBundle != springboardBundle {
            let sb = XCUIApplication(bundleIdentifier: springboardBundle)
            if let sbSnap = try? sb.snapshot() {
                snap = sbSnap
                partial = true
            }
        }
        guard let root = snap else {
            return [
                "ok": false,
                "bundle": targetBundle,
                "error": snapErr?.localizedDescription ?? "failed to capture accessibility snapshot"
            ]
        }

        let orient = XCUIDevice.shared.orientation
        let isLandscape = (orient == .landscapeLeft || orient == .landscapeRight)
        let screen = UIScreen.main
        let nativeScale = Double(screen.nativeScale)
        let uiScale = Double(screen.scale)
        let scale = nativeScale > 0 ? nativeScale : (uiScale > 0 ? uiScale : 3.0)
        var rootW = Double(root.frame.size.width)
        var rootH = Double(root.frame.size.height)
        if rootW <= 0 || rootH <= 0 {
            let sbSize = XCUIApplication(bundleIdentifier: "com.apple.springboard").frame.size
            if sbSize.width > 0 && sbSize.height > 0 {
                rootW = Double(sbSize.width)
                rootH = Double(sbSize.height)
            } else if screen.nativeBounds.size.width > 0 && screen.nativeBounds.size.height > 0 && nativeScale > 0 {
                rootW = Double(screen.nativeBounds.size.width) / nativeScale
                rootH = Double(screen.nativeBounds.size.height) / nativeScale
            } else {
                let b = screen.bounds
                rootW = Double(b.width)
                rootH = Double(b.height)
            }
        }
        // 横屏下部分系统根节点仍回报竖屏宽高，此处按实际朝向校正根尺寸。
        if isLandscape && rootW < rootH {
            swap(&rootW, &rootH)
        }

        let deadline = t0 + 1.6
        var nodes: [[String: Any]] = []
        var hasFocusedSecure = false
        var hitLimit = false

        flatten(
            root,
            depth: 0,
            maxDepth: clampedDepth,
            maxNodes: clampedNodes,
            deadline: deadline,
            hasFocusedSecure: &hasFocusedSecure,
            hitLimit: &hitLimit,
            out: &nodes
        )
        if hitLimit {
            partial = true
        }

        // 若前台非 SpringBoard，额外轻量检查 SpringBoard 系统弹窗并合入。
        if targetBundle != springboardBundle {
            let sb = XCUIApplication(bundleIdentifier: springboardBundle)
            let alert = sb.alerts.firstMatch
            if alert.exists, let alertSnap = try? alert.snapshot() {
                var alertNodes: [[String: Any]] = []
                flatten(
                    alertSnap,
                    depth: 0,
                    maxDepth: 8,
                    maxNodes: 40,
                    deadline: CFAbsoluteTimeGetCurrent() + 0.4,
                    hasFocusedSecure: &hasFocusedSecure,
                    hitLimit: &hitLimit,
                    out: &alertNodes
                )
                nodes.append(contentsOf: alertNodes)
            }
        }

        let elapsedMs = Int((CFAbsoluteTimeGetCurrent() - t0) * 1000)
        return [
            "ok": true,
            "bundle": targetBundle,
            "elapsedMs": elapsedMs,
            "orientation": orientationName(orient),
            "scale": scale,
            "partial": partial,
            "hasFocusedSecureField": hasFocusedSecure,
            "rootFrame": ["x": 0, "y": 0, "w": rootW, "h": rootH],
            "nodes": nodes
        ]
    }

    private static func flatten(
        _ s: XCUIElementSnapshot,
        depth: Int,
        maxDepth: Int,
        maxNodes: Int,
        deadline: CFAbsoluteTime,
        hasFocusedSecure: inout Bool,
        hitLimit: inout Bool,
        out: inout [[String: Any]]
    ) {
        if out.count >= maxNodes || CFAbsoluteTimeGetCurrent() > deadline {
            hitLimit = true
            return
        }
        if depth > maxDepth {
            hitLimit = true
            return
        }

        let isSecure = (s.elementType == .secureTextField)
        let focused = hasEffectiveFocus(s)
        if isSecure && focused {
            hasFocusedSecure = true
        }
        let frame = s.frame
        let validFrame = frame.size.width > 0 && frame.size.height > 0 && frame.origin.x.isFinite && frame.origin.y.isFinite

        let label = s.label
        let title = isSecure ? "" : s.title
        let ident = s.identifier
        let val = isSecure ? "" : stringValue(s.value)
        let role = elementTypeName(s.elementType)

        let interactive = isInteractiveType(s.elementType)
        let indicator = isIndicatorType(s.elementType)
        let scrollContainer = isScrollContainerType(s.elementType)
        if s.elementType != .application && validFrame && (!label.isEmpty || !title.isEmpty || !ident.isEmpty || !val.isEmpty || interactive || indicator || scrollContainer) {
            var traits: [String] = []
            if isSecure { traits.append("password") }
            if s.isSelected { traits.append("selected") }
            if focused { traits.append("focused") }
            if !s.isEnabled { traits.append("disabled") }

            out.append([
                "type": role,
                "label": label,
                "title": title,
                "id": ident,
                "value": val,
                "enabled": s.isEnabled,
                "selected": s.isSelected,
                "focused": focused,
                "secure": isSecure,
                "traits": traits,
                "frame": [
                    Double(frame.origin.x),
                    Double(frame.origin.y),
                    Double(frame.size.width),
                    Double(frame.size.height)
                ]
            ])
        }
        for child in s.children {
            flatten(
                child,
                depth: depth + 1,
                maxDepth: maxDepth,
                maxNodes: maxNodes,
                deadline: deadline,
                hasFocusedSecure: &hasFocusedSecure,
                hitLimit: &hitLimit,
                out: &out
            )
            if hitLimit {
                return
            }
        }
    }

    // 遍历 SpringBoard 所有场景卡（"card:<bundleId>:sceneID:..."），仅返回确实处于 runningForeground 的应用包名。
    private static func extractForegroundBundle(from s: XCUIElementSnapshot) -> String? {
        var seen = Set<String>()
        return findRunningForegroundCard(in: s, depth: 0, seen: &seen)
    }

    private static func findRunningForegroundCard(in s: XCUIElementSnapshot, depth: Int, seen: inout Set<String>) -> String? {
        if depth > 12 { return nil }
        let ident = s.identifier
        if ident.hasPrefix("card:") {
            let parts = ident.split(separator: ":")
            if parts.count >= 2 {
                let bid = String(parts[1])
                if isUserForegroundCandidate(bid) && !seen.contains(bid) {
                    seen.insert(bid)
                    if XCUIApplication(bundleIdentifier: bid).state == .runningForeground {
                        return bid
                    }
                }
            }
        }
        for child in s.children {
            if let found = findRunningForegroundCard(in: child, depth: depth + 1, seen: &seen) {
                return found
            }
        }
        return nil
    }

    private static func stringValue(_ v: Any?) -> String {
        guard let v = v else { return "" }
        if let s = v as? String { return s }
        if let n = v as? NSNumber { return n.stringValue }
        return ""
    }

    private static func isInteractiveType(_ t: XCUIElement.ElementType) -> Bool {
        switch t {
        case .button, .textField, .secureTextField, .searchField, .textView,
             .switch, .slider, .toggle, .link, .cell, .tab, .segmentedControl, .stepper:
            return true
        default:
            return false
        }
    }

    private static func isIndicatorType(_ t: XCUIElement.ElementType) -> Bool {
        switch t {
        case .activityIndicator, .progressIndicator:
            return true
        default:
            return false
        }
    }

    private static func isScrollContainerType(_ t: XCUIElement.ElementType) -> Bool {
        switch t {
        case .scrollView, .table, .collectionView:
            return true
        default:
            return false
        }
    }

    private static func elementTypeName(_ t: XCUIElement.ElementType) -> String {
        switch t {
        case .button: return "Button"
        case .staticText: return "StaticText"
        case .textField: return "TextField"
        case .secureTextField: return "SecureTextField"
        case .searchField: return "SearchField"
        case .textView: return "TextView"
        case .switch: return "Switch"
        case .slider: return "Slider"
        case .toggle: return "Toggle"
        case .link: return "Link"
        case .cell: return "Cell"
        case .image: return "Image"
        case .icon: return "Icon"
        case .tab: return "Tab"
        case .navigationBar: return "NavigationBar"
        case .tabBar: return "TabBar"
        case .alert: return "Alert"
        case .sheet: return "Sheet"
        case .keyboard: return "Keyboard"
        case .key: return "Key"
        case .scrollView: return "ScrollView"
        case .table: return "Table"
        case .collectionView: return "CollectionView"
        case .segmentedControl: return "SegmentedControl"
        case .webView: return "WebView"
        case .activityIndicator: return "ActivityIndicator"
        case .progressIndicator: return "ProgressIndicator"
        default: return "Other"
        }
    }
}
