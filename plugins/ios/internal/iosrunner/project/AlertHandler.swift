import XCTest
import Foundation

enum AlertHandler {
    private static let springboardBundle = "com.apple.springboard"

    private static func findAlert() -> XCUIElement? {
        let sb = XCUIApplication(bundleIdentifier: springboardBundle)
        let sbAlert = sb.alerts.firstMatch
        if sbAlert.exists {
            return sbAlert
        }
        let fgBundle = AXSnapshot.activeForegroundBundleID()
        if fgBundle != springboardBundle {
            let fgAlert = XCUIApplication(bundleIdentifier: fgBundle).alerts.firstMatch
            if fgAlert.exists {
                return fgAlert
            }
        }
        return nil
    }

    static func handleAlert(action: String, label: String?) -> [String: Any] {
        guard let alert = findAlert() else {
            return ["ok": true, "present": false, "buttons": []]
        }
        let buttonsQuery = alert.buttons
        let count = buttonsQuery.count
        var labels: [String] = []
        for i in 0..<count {
            labels.append(buttonsQuery.element(boundBy: i).label)
        }
        let act = action.lowercased()
        if act == "buttons" || act == "list" || act == "status" {
            return ["ok": true, "present": true, "title": alert.label, "buttons": labels]
        }

        if act == "tap", let want = label, !want.isEmpty {
            for i in 0..<count {
                let btn = buttonsQuery.element(boundBy: i)
                if btn.label.caseInsensitiveCompare(want) == .orderedSame ||
                   btn.label.localizedCaseInsensitiveContains(want) {
                    btn.tap()
                    return ["ok": true, "present": true, "tapped": btn.label, "buttons": labels]
                }
            }
            return ["ok": false, "present": true, "error": "alert button \(want) not found", "buttons": labels]
        }

        if count == 0 {
            return ["ok": false, "present": true, "error": "alert has no buttons"]
        }

        if act == "dismiss" {
            let dismissHints = ["cancel", "don't allow", "dont allow", "deny", "not now", "dismiss", "no", "close"]
            for i in 0..<count {
                let low = labels[i].lowercased()
                if dismissHints.contains(where: { low.contains($0) }) {
                    buttonsQuery.element(boundBy: i).tap()
                    return ["ok": true, "present": true, "tapped": labels[i], "buttons": labels]
                }
            }
            buttonsQuery.element(boundBy: 0).tap()
            return ["ok": true, "present": true, "tapped": labels[0], "buttons": labels]
        }

        // accept: 优先匹配 Allow / OK / Continue / Open 等正向语义按钮，否则点击最后一个主按钮。
        let acceptHints = ["allow", "ok", "continue", "open", "trust", "yes", "confirm", "accept"]
        for i in 0..<count {
            let low = labels[i].lowercased()
            if !low.contains("don't") && !low.contains("dont") && acceptHints.contains(where: { low.contains($0) }) {
                buttonsQuery.element(boundBy: i).tap()
                return ["ok": true, "present": true, "tapped": labels[i], "buttons": labels]
            }
        }
        let targetIdx = count - 1
        buttonsQuery.element(boundBy: targetIdx).tap()
        return ["ok": true, "present": true, "tapped": labels[targetIdx], "buttons": labels]
    }

    static func handlePerform(x: Double, y: Double, action: String, value: Double?, bundle: String?, portraitW: Double = 0, portraitH: Double = 0, interfaceOrient: Int = UIInterfaceOrientation.portrait.rawValue) -> [String: Any] {
        let act = action.lowercased()
        if act == "toggle" {
            return InputSynthesizer.tap(x: x, y: y, doubleTap: false, portraitW: portraitW, portraitH: portraitH, interfaceOrient: interfaceOrient)
        }
        if act == "adjust" {
            guard let rawVal = value else {
                return ["ok": false, "error": "value (0..1) is required for adjust"]
            }
            let pos = max(0.0, min(1.0, rawVal))
            let targetBundle = (bundle != nil && !(bundle!.isEmpty)) ? bundle! : AXSnapshot.activeForegroundBundleID()
            let app = XCUIApplication(bundleIdentifier: targetBundle)
            let pt = CGPoint(x: x, y: y)
            let sliders = app.sliders
            let count = sliders.count
            for i in 0..<count {
                let s = sliders.element(boundBy: i)
                if s.exists && s.frame.insetBy(dx: -12, dy: -12).contains(pt) {
                    s.adjust(toNormalizedSliderPosition: CGFloat(pos))
                    return ["ok": true, "action": "adjust", "value": pos]
                }
            }
            return ["ok": false, "error": "no slider found at target coordinate"]
        }
        return ["ok": false, "error": "unsupported perform action \(action)"]
    }
}
