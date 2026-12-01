import Flutter
import UIKit

/// 折叠屏铰链姿态与保留区域采集，通过 `posse/desk/posture` 事件流推送给 Flutter。
/// 仅在状态、角度（按 1 度量化去抖）或区域变化时推送，并在 `onListen` 时立即发送当前快照。
final class DeskPosture: NSObject, FlutterStreamHandler {
  static let shared = DeskPosture()

  private struct Snapshot: Equatable {
    var status: String
    var quantizedDegree: Int?
    var divisions: [[Double]]
    var occlusions: [[Double]]
  }

  private var channel: FlutterEventChannel?
  private var sink: FlutterEventSink?
  private var status = "unknown"
  private var angle: Double?
  private var divisions: [[Double]] = []
  private var occlusions: [[Double]] = []
  private var lastSent: Snapshot?

  static func install(messenger: FlutterBinaryMessenger) {
    let channel = FlutterEventChannel(
      name: "posse/desk/posture",
      binaryMessenger: messenger
    )
    channel.setStreamHandler(shared)
    shared.channel = channel
  }

  func onListen(
    withArguments arguments: Any?,
    eventSink events: @escaping FlutterEventSink
  ) -> FlutterError? {
    sink = events
    let snap = currentSnapshot()
    lastSent = snap
    events(payload())
    return nil
  }

  func onCancel(withArguments arguments: Any?) -> FlutterError? {
    sink = nil
    lastSent = nil
    return nil
  }

  func updateHinge(status: String, angle: Double?, divisions: [[Double]], occlusions: [[Double]]) {
    self.status = status
    self.angle = angle
    self.divisions = divisions
    self.occlusions = occlusions
    emitIfChanged()
  }

  func updateRegions(divisions: [[Double]], occlusions: [[Double]]) {
    self.divisions = divisions
    self.occlusions = occlusions
    emitIfChanged()
  }

  private func currentSnapshot() -> Snapshot {
    let quantized: Int?
    if let angle, angle.isFinite {
      quantized = Int((angle * 180.0 / .pi).rounded())
    } else {
      quantized = nil
    }
    return Snapshot(
      status: status,
      quantizedDegree: quantized,
      divisions: divisions,
      occlusions: occlusions
    )
  }

  private func payload() -> [String: Any] {
    [
      "status": status,
      "angle": angle ?? NSNull(),
      "divisions": divisions,
      "occlusions": occlusions,
    ]
  }

  private func emitIfChanged() {
    guard let sink else { return }
    let snap = currentSnapshot()
    if snap == lastSent { return }
    lastSent = snap
    sink(payload())
  }
}

/// 看桌面时把屏幕顶边和底边的系统手势延后：手指从边缘拖画面，
/// 系统要等这一下没被界面吃掉才拉通知中心或回主屏幕。
/// Flutter 没有这个开关，故事板里的根控制器用这一层，离开页面改回空。
/// 看桌面的方向也锁在这一层（[DeskOrientation]）；半折姿态下临时放开单向方向锁。
@objc(PosseFlutterViewController)
final class PosseFlutterViewController: FlutterViewController {
  static var deskDefersEdges = false
  static var deskOrientations: UIInterfaceOrientationMask?
  static var hingePartiallyOpen = false

  override var supportedInterfaceOrientations: UIInterfaceOrientationMask {
    if Self.deskOrientations != nil && Self.hingePartiallyOpen {
      return .allButUpsideDown
    }
    return Self.deskOrientations ?? super.supportedInterfaceOrientations
  }

  override var preferredScreenEdgesDeferringSystemGestures: UIRectEdge {
    if Self.deskDefersEdges {
      return [.top, .bottom]
    }
    return super.preferredScreenEdgesDeferringSystemGestures
  }

  override func viewDidLoad() {
    super.viewDidLoad()
    installHingeInteraction()
  }

  override func viewDidLayoutSubviews() {
    super.viewDidLayoutSubviews()
    publishReservedRegions()
  }

  private func installHingeInteraction() {
    #if compiler(>=6.4)
    if #available(iOS 27.1, *) {
      let interaction = UIHingeInteraction { [weak self] _, update in
        guard let self else { return }
        let hinge = update.hinge
        let statusName: String
        let partiallyOpen: Bool
        let angleValue: Double?
        if let hinge {
          switch hinge.status {
          case .closed:
            statusName = "closed"
            partiallyOpen = false
          case .partiallyOpen:
            statusName = "partiallyOpen"
            partiallyOpen = true
          case .fullyOpen:
            statusName = "fullyOpen"
            partiallyOpen = false
          case .unknown:
            statusName = "unknown"
            partiallyOpen = false
          @unknown default:
            statusName = "unknown"
            partiallyOpen = false
          }
          let radians = Double(hinge.angle)
          angleValue = radians.isFinite ? radians : nil
        } else {
          statusName = "unknown"
          partiallyOpen = false
          angleValue = nil
        }
        let regions = self.readReservedRegions()
        DeskPosture.shared.updateHinge(
          status: statusName,
          angle: angleValue,
          divisions: regions.divisions,
          occlusions: regions.occlusions
        )
        if Self.hingePartiallyOpen != partiallyOpen {
          Self.hingePartiallyOpen = partiallyOpen
          DeskOrientation.syncForHingeChange(partiallyOpen: partiallyOpen)
        }
      }
      view.addInteraction(interaction)
    }
    #endif
  }

  private func publishReservedRegions() {
    #if compiler(>=6.4)
    if #available(iOS 27.1, *) {
      let regions = readReservedRegions()
      DeskPosture.shared.updateRegions(
        divisions: regions.divisions,
        occlusions: regions.occlusions
      )
    }
    #endif
  }

  #if compiler(>=6.4)
  @available(iOS 27.1, *)
  private func readReservedRegions() -> (divisions: [[Double]], occlusions: [[Double]]) {
    let divisions = activeRects(view.reservedRegions(kind: .division))
    let occlusions = activeRects(view.reservedRegions(kind: .occlusion))
    return (divisions, occlusions)
  }

  @available(iOS 27.1, *)
  private func activeRects(_ regions: [UIView.ReservedRegion]) -> [[Double]] {
    regions.compactMap { region in
      guard region.isActive else { return nil }
      let rect = region.frame
      guard !rect.isNull, !rect.isInfinite, rect.size.width > 0 || rect.size.height > 0 else {
        return nil
      }
      return [
        Double(rect.origin.x),
        Double(rect.origin.y),
        Double(rect.size.width),
        Double(rect.size.height),
      ]
    }
  }
  #endif
}

enum DeskEdges {
  static func install(messenger: FlutterBinaryMessenger) {
    let channel = FlutterMethodChannel(
      name: "posse/desk/edges",
      binaryMessenger: messenger
    )
    channel.setMethodCallHandler { call, result in
      guard call.method == "set" else {
        result(FlutterMethodNotImplemented)
        return
      }
      let on = call.arguments as? Bool ?? false
      DispatchQueue.main.async {
        PosseFlutterViewController.deskDefersEdges = on
        for scene in UIApplication.shared.connectedScenes {
          guard let windowScene = scene as? UIWindowScene else { continue }
          for window in windowScene.windows {
            window.rootViewController?
              .setNeedsUpdateOfScreenEdgesDeferringSystemGestures()
          }
        }
        result(nil)
      }
    }
  }
}

/// 看桌面锁方向、离开时放开。不用 SystemChrome：放开时它把「全部方向」交给 requestGeometryUpdate，
/// 系统先转到横屏再按传感器转回竖屏，回到首页闪一下横屏。只让系统重新问支持的方向也不行：手机朝向没变化时
/// 系统不转，竖着拿手机从横屏返回，首页留在横屏。所以放开时看手机实际朝向，不是横着拿就转回竖屏。
enum DeskOrientation {
  static func install(messenger: FlutterBinaryMessenger) {
    // 锁着横屏时 UIDevice 的朝向也要跟着传感器走，放开时才知道手机是怎么拿的
    UIDevice.current.beginGeneratingDeviceOrientationNotifications()
    let channel = FlutterMethodChannel(
      name: "posse/desk/orientation",
      binaryMessenger: messenger
    )
    channel.setMethodCallHandler { call, result in
      let mask: UIInterfaceOrientationMask?
      switch call.method {
      case "lock":
        mask = (call.arguments as? Bool ?? false) ? .landscape : .portrait
      case "release":
        mask = nil
      default:
        result(FlutterMethodNotImplemented)
        return
      }
      DispatchQueue.main.async {
        PosseFlutterViewController.deskOrientations = mask
        applyMask(mask)
        result(nil)
      }
    }
  }

  /// 铰链进入或离开半折状态时刷新方向支持；仅在看桌面方向锁生效期间干预方向。
  static func syncForHingeChange(partiallyOpen: Bool) {
    guard let mask = PosseFlutterViewController.deskOrientations else {
      return
    }
    if partiallyOpen {
      for scene in UIApplication.shared.connectedScenes {
        guard let windowScene = scene as? UIWindowScene else { continue }
        for window in windowScene.windows {
          if #available(iOS 16.0, *) {
            window.rootViewController?.setNeedsUpdateOfSupportedInterfaceOrientations()
          }
        }
      }
      return
    }
    applyMask(mask)
  }

  private static func applyMask(_ mask: UIInterfaceOrientationMask?) {
    for scene in UIApplication.shared.connectedScenes {
      guard let windowScene = scene as? UIWindowScene else { continue }
      for window in windowScene.windows {
        if #available(iOS 16.0, *) {
          window.rootViewController?.setNeedsUpdateOfSupportedInterfaceOrientations()
        }
      }
      // 半折状态下放开单向方向锁，不强行旋转到单一方向。
      if PosseFlutterViewController.hingePartiallyOpen {
        continue
      }
      if let mask {
        rotate(windowScene, to: mask)
      } else if !UIDevice.current.orientation.isLandscape {
        rotate(windowScene, to: .portrait)
      }
    }
    if mask == nil && !PosseFlutterViewController.hingePartiallyOpen, #unavailable(iOS 16.0) {
      UIViewController.attemptRotationToDeviceOrientation()
    }
  }

  /// 锁的方向不含现在的方向时转过去。
  private static func rotate(_ scene: UIWindowScene, to mask: UIInterfaceOrientationMask) {
    if mask.contains(UIInterfaceOrientationMask(rawValue: 1 << scene.interfaceOrientation.rawValue)) {
      return
    }
    if #available(iOS 16.0, *) {
      scene.requestGeometryUpdate(.iOS(interfaceOrientations: mask)) { error in
        NSLog("desk: rotate failed: %@", error.localizedDescription)
      }
    } else {
      let target: UIInterfaceOrientation = mask == .portrait ? .portrait : .landscapeRight
      UIDevice.current.setValue(target.rawValue, forKey: "orientation")
      UIViewController.attemptRotationToDeviceOrientation()
    }
  }
}
