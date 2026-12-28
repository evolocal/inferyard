import AppKit
import ApplicationServices
import Carbon
import XCTest

@MainActor
class StudioUITestCase: XCTestCase {
    var app: XCUIApplication!
    private var savedInputSourceBeforeTest: TISInputSource?
    private var launchedAppURL: URL?
    private var foreignOverlayMonitor: NSObjectProtocol?

    var mainWindow: XCUIElement {
        app.windows.matching(NSPredicate(format: "title CONTAINS %@", "InferYard Studio")).firstMatch
    }

    var screenshotWindow: XCUIElement { mainWindow }
    var contentScrollView: XCUIElement {
        let scrollViews = screenshotWindow.children(matching: .scrollView)
        let candidates: [(XCUIElement, CGRect)] = scrollViews.allElementsBoundByIndex.compactMap { s in
            guard s.exists else { return nil }
            let f = s.frame
            return f.isEmpty ? nil : (s, f)
        }
        return candidates.max(by: { $0.1.width < $1.1.width })?.0 ?? scrollViews.firstMatch
    }
    var failureScreenshotName: String { "Failed Studio window" }
    var defaultPollInterval: TimeInterval { 0.2 }
    var defaultClickTimeout: TimeInterval { 15 }

    func launchStudioApp(
        appEnvKey: String, homeEnvKey: String, skipReason: String,
        hostLockDirEnvKey: String? = nil, extraEnvKeys: [String] = [],
        activate: Bool = true, windowTimeout: TimeInterval = 20, exactWindowTitle: String? = nil
    ) throws {
        continueAfterFailure = false
        let env = ProcessInfo.processInfo.environment
        guard let appPath = env[appEnvKey], let home = env[homeEnvKey], !appPath.isEmpty, !home.isEmpty else {
            throw XCTSkip(skipReason)
        }
        let appURL = URL(fileURLWithPath: appPath)
        launchedAppURL = appURL
        app = XCUIApplication(url: appURL)
        app.launchEnvironment["HOME"] = home
        app.launchEnvironment["MYGO_LOCALE"] = "zh-Hans"
        if let hostLockDirEnvKey, let hostDir = env[hostLockDirEnvKey], !hostDir.isEmpty {
            app.launchEnvironment["INFERYARD_HOST_LOCK_DIR"] = hostDir
            app.launchEnvironment["INFERYARD_DEV_HOST_STATE_PATH"] = (hostDir as NSString).appendingPathComponent("host-state.json")
        }
        for key in extraEnvKeys {
            if let value = env[key], !value.isEmpty { app.launchEnvironment[key] = value }
        }
        if let existing = foreignOverlayMonitor {
            removeUIInterruptionMonitor(existing)
            foreignOverlayMonitor = nil
        }
        foreignOverlayMonitor = addUIInterruptionMonitor(withDescription: "Ignore unrelated desktop overlays") { [weak self] element in
            guard let self else { return false }
            if self.dismissSystemLocalNetworkPromptIfPresent() {
                return true
            }
            let desc = element.description
            let allowedApps = [
                "com.apple.UserNotificationCenter",
                "com.apple.coreservices.uiagent",
                "com.apple.notificationcenterui",
                "com.apple.SecurityAgent",
                "com.apple.BluetoothSetupAssistant",
                "local.inferyard",
                "InferYard Studio",
            ]
            if desc.contains("Application '") && !allowedApps.contains(where: { desc.contains($0) }) {
                self.app.activate()
                return true
            }
            return false
        }
        app.launch()
        if activate { app.activate() }
        expectExists(exactWindowTitle.map { app.windows[$0] } ?? mainWindow, timeout: windowTimeout)
        XCTAssertFalse(app.windows["InferYard Studio · UI 调试"].exists)
        ensureASCIIKeyboardLayoutInputSource()
    }

    override func tearDownWithError() throws {
        defer {
            if let monitor = foreignOverlayMonitor {
                removeUIInterruptionMonitor(monitor)
                foreignOverlayMonitor = nil
            }
            restoreInputSourceIfNeeded()
        }
        guard let app, app.state != .notRunning else { return }
        if let testRun, testRun.totalFailureCount > 0 {
            if screenshotWindow.exists { keepScreenshot(failureScreenshotName) }
            let tree = XCTAttachment(string: app.debugDescription)
            tree.name = "Accessibility tree"; tree.lifetime = .keepAlways; add(tree)
        }
        app.terminate()
    }

    @discardableResult
    func poll(timeout: TimeInterval, pollInterval: TimeInterval? = nil, failFast: (() -> String?)? = nil, condition: () -> Bool) -> Bool {
        let interval = pollInterval ?? defaultPollInterval
        let deadline = ProcessInfo.processInfo.systemUptime + timeout
        while true {
            if condition() { return true }
            if let reason = failFast?(), !reason.isEmpty { return false }
            let remaining = deadline - ProcessInfo.processInfo.systemUptime
            if remaining <= 0 { return false }
            RunLoop.current.run(until: Date().addingTimeInterval(min(interval, remaining)))
        }
    }

    func wait(
        _ description: String,
        timeout: TimeInterval,
        pollInterval: TimeInterval? = nil,
        failFast: (() -> String?)? = nil,
        file: StaticString = #filePath,
        line: UInt = #line,
        condition: @escaping () -> Bool
    ) {
        var abortReason: String?
        let ok = poll(timeout: timeout, pollInterval: pollInterval, failFast: {
            guard let reason = failFast?(), !reason.isEmpty else { return nil }
            abortReason = reason
            return reason
        }, condition: condition)
        if !ok {
            let msg = abortReason.map { "\(description) (aborted early: \($0))" } ?? description
            XCTFail(msg, file: file, line: line)
        }
    }

    func expectExists(_ element: XCUIElement, timeout: TimeInterval) {
        wait("Element must exist: \(element)", timeout: timeout) { element.exists }
    }

    func text(_ value: String) -> XCUIElement {
        // Restrict AXValue string matching to text/input/picker elements so recycled non-text
        // controls (e.g. Button/Group) carrying a stale AXValue from a previous StaticText node
        // cannot falsely match visible text queries.
        let valueTypes: [NSNumber] = [
            NSNumber(value: XCUIElement.ElementType.staticText.rawValue),
            NSNumber(value: XCUIElement.ElementType.textField.rawValue),
            NSNumber(value: XCUIElement.ElementType.textView.rawValue),
            NSNumber(value: XCUIElement.ElementType.searchField.rawValue),
            NSNumber(value: XCUIElement.ElementType.comboBox.rawValue),
            NSNumber(value: XCUIElement.ElementType.popUpButton.rawValue),
        ]
        return app.descendants(matching: .any).matching(
            NSPredicate(format: "label == %@ OR (elementType IN %@ AND value == %@)", value, valueTypes, value)
        ).firstMatch
    }

    func textExists(_ value: String) -> Bool { text(value).exists }

    func textContaining(_ substring: String) -> XCUIElement {
        app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", substring, substring)).firstMatch
    }

    func anyTextContains(_ substring: String) -> Bool {
        app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS[c] %@ OR title CONTAINS[c] %@", substring, substring)).firstMatch.exists
    }

    func descendantStartingWith(_ prefix: String) -> XCUIElement {
        app.descendants(matching: .any).matching(NSPredicate(format: "label BEGINSWITH %@ OR title BEGINSWITH %@", prefix, prefix)).firstMatch
    }

    func expectText(_ value: String, timeout: TimeInterval = 10) {
        let element = text(value)
        wait("Missing text: \(value)", timeout: timeout) { element.exists }
    }

    func expectTextContaining(_ substring: String, timeout: TimeInterval = 10) {
        let element = textContaining(substring)
        wait("Missing text containing: \(substring)", timeout: timeout) { element.exists }
    }

    func buttonMatching(_ label: String) -> XCUIElement {
        let escaped = NSRegularExpression.escapedPattern(for: label)
        // Match sidebar nav buttons with a numeric count badge and optional activity/update suffix
        // (e.g. "引擎 · 3 · 3 个引擎可更新", "引擎 · 1 个安装中") without matching footer status icons
        // such as "引擎 · 已停止" or "引擎 · 运行中".
        let counted = "^\(escaped) · [0-9]+(?: · .+| [^·]+)?$"
        let pred = NSPredicate(format: "title == %@ OR label == %@ OR title MATCHES %@ OR label MATCHES %@", label, label, counted, counted)
        return app.buttons.matching(pred).firstMatch
    }

    func expectInstalledModelCard(title: String, format: String, timeout: TimeInterval = 10) {
        let card = app.groups.matching(NSPredicate(format: "label == %@ OR title == %@", title, title)).firstMatch
        let titleEl = card.staticTexts.matching(NSPredicate(format: "label == %@ OR value == %@", title, title)).firstMatch
        let formatPrefix = "\(format) · "
        let formatMid = " · \(format)"
        let formatEl = card.staticTexts.matching(
            NSPredicate(
                format: "label == %@ OR value == %@ OR label BEGINSWITH %@ OR value BEGINSWITH %@ OR label CONTAINS %@ OR value CONTAINS %@",
                format, format, formatPrefix, formatPrefix, formatMid, formatMid
            )
        ).firstMatch
        wait("Missing installed model card: \(title) (\(format))", timeout: timeout) { card.exists && titleEl.exists && formatEl.exists }
    }

    func keepScreenshot(_ name: String) {
        guard screenshotWindow.exists else { return }
        let shot = screenshotWindow.screenshot()
        if let dir = ProcessInfo.processInfo.environment["INFERYARD_UI_SCREENSHOT_DIR"], !dir.isEmpty {
            let url = URL(fileURLWithPath: dir, isDirectory: true)
            try? FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
            let safeName = name.replacingOccurrences(of: "/", with: "-")
            try? shot.pngRepresentation.write(to: url.appendingPathComponent("\(safeName).png"))
        }
        let attachment = XCTAttachment(screenshot: shot)
        attachment.name = name; attachment.lifetime = .keepAlways; add(attachment)
    }

    @discardableResult
    func dismissSystemLocalNetworkPromptIfPresent(maxAlerts: Int = 4) -> Bool {
        // Dismiss macOS Sequoia Local Network privacy alert(s) ("Allow ... to find devices on local networks?")
        // that can stack over the Studio window when loopback/LAN sockets bind during CI runs.
        // Scope strictly to containers whose text identifies a Local Network prompt so unrelated
        // NotificationCenter or CoreServicesUIAgent alerts are never clicked.
        let promptMarkers = ["local network", "devices on your networks", "本地网络", "局域网"]
        let markerPred = NSCompoundPredicate(orPredicateWithSubpredicates: promptMarkers.map {
            NSPredicate(format: "label CONTAINS[c] %@ OR title CONTAINS[c] %@ OR value CONTAINS[c] %@", $0, $0, $0)
        })
        let allowLabels = ["Allow", "允许"]
        let denyLabels = ["Don’t Allow", "Don't Allow", "不允许"]
        let allowPred = NSPredicate(format: "title IN %@ OR label IN %@", allowLabels, allowLabels)
        let denyPred = NSPredicate(format: "title IN %@ OR label IN %@", denyLabels, denyLabels)
        let bundleIDs = ["com.apple.UserNotificationCenter", "com.apple.coreservices.uiagent", "com.apple.notificationcenterui"]
        var anyDismissed = false
        for _ in 0..<maxAlerts {
            var dismissedThisPass = false
            for bid in bundleIDs {
                let sys = XCUIApplication(bundleIdentifier: bid)
                guard sys.state != .notRunning, sys.state != .unknown,
                      sys.windows.firstMatch.exists || sys.dialogs.firstMatch.exists else { continue }
                let containers = (sys.dialogs.firstMatch.exists ? sys.dialogs.allElementsBoundByIndex : [])
                    + (sys.windows.firstMatch.exists ? sys.windows.allElementsBoundByIndex : [])
                var targetButton: XCUIElement?
                var targetScore = -1
                for container in containers where container.exists {
                    // Use .firstMatch.exists (never .allElementsBoundByIndex on a transient container)
                    // so a system dialog disappearing mid-query returns false instead of throwing XCTest snapshot errors.
                    guard container.staticTexts.matching(markerPred).firstMatch.exists else { continue }
                    let allowBtn = container.buttons.matching(allowPred).firstMatch
                    let denyBtn = container.buttons.matching(denyPred).firstMatch
                    for (isAllow, btn) in [(true, allowBtn), (false, denyBtn)] where btn.exists {
                        let f = btn.frame
                        guard f.width > 1 && f.height > 1 else { continue }
                        // Priority: hittable Allow (3) > hittable other (2) > non-hittable Allow (1) > non-hittable other (0).
                        let score = (btn.isHittable ? 2 : 0) + (isAllow ? 1 : 0)
                        if score > targetScore {
                            targetScore = score
                            targetButton = btn
                            if score == 3 { break }
                        }
                    }
                    if targetScore == 3 { break }
                }
                guard let target = targetButton, target.exists else { continue }
                if target.isHittable {
                    target.click()
                } else {
                    target.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).click()
                }
                dismissedThisPass = true
                anyDismissed = true
                RunLoop.current.run(until: Date().addingTimeInterval(0.15))
                break
            }
            if !dismissedThisPass { break }
        }
        if anyDismissed {
            app.activate()
            RunLoop.current.run(until: Date().addingTimeInterval(0.25))
        }
        return anyDismissed
    }

    func dismissFloatingNotificationsIfPresent(maxAttempts: Int = 4) {
        _ = dismissSystemLocalNetworkPromptIfPresent()
        let pred = NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "关闭通知：", "关闭通知：")
        for _ in 0..<maxAttempts {
            let btn = app.buttons.matching(pred).firstMatch
            guard btn.exists && btn.isHittable else { break }
            btn.click()
        }
    }

    private static func tisStringProperty(_ source: TISInputSource, _ key: CFString) -> String? {
        guard let raw = TISGetInputSourceProperty(source, key) else { return nil }
        return Unmanaged<CFString>.fromOpaque(raw).takeUnretainedValue() as String
    }

    private static func tisBoolProperty(_ source: TISInputSource, _ key: CFString) -> Bool {
        guard let raw = TISGetInputSourceProperty(source, key) else { return false }
        return CFBooleanGetValue(Unmanaged<CFBoolean>.fromOpaque(raw).takeUnretainedValue())
    }

    private static func isSafeASCIIKeyboardLayout(_ source: TISInputSource) -> Bool {
        tisStringProperty(source, kTISPropertyInputSourceType) == (kTISTypeKeyboardLayout as String)
            && tisBoolProperty(source, kTISPropertyInputSourceIsASCIICapable)
    }

    private static func isSelectableEnabledASCIIKeyboardLayout(_ source: TISInputSource) -> Bool {
        isSafeASCIIKeyboardLayout(source)
            && tisBoolProperty(source, kTISPropertyInputSourceIsEnabled)
            && tisBoolProperty(source, kTISPropertyInputSourceIsSelectCapable)
    }

    private static func selectableASCIIKeyboardLayout() -> TISInputSource? {
        if let ascii = TISCopyCurrentASCIICapableKeyboardLayoutInputSource()?.takeRetainedValue(),
           isSelectableEnabledASCIIKeyboardLayout(ascii) {
            return ascii
        }
        let filter: CFDictionary = [
            kTISPropertyInputSourceCategory as String: kTISCategoryKeyboardInputSource as String,
            kTISPropertyInputSourceType as String: kTISTypeKeyboardLayout as String,
            kTISPropertyInputSourceIsASCIICapable as String: kCFBooleanTrue as Any,
            kTISPropertyInputSourceIsSelectCapable as String: kCFBooleanTrue as Any,
            kTISPropertyInputSourceIsEnabled as String: kCFBooleanTrue as Any,
        ] as CFDictionary
        guard let list = TISCreateInputSourceList(filter, false)?.takeRetainedValue() as? [TISInputSource] else {
            return nil
        }
        for preferredID in ["com.apple.keylayout.ABC", "com.apple.keylayout.US"] {
            if let match = list.first(where: { tisStringProperty($0, kTISPropertyInputSourceID) == preferredID }) {
                return match
            }
        }
        return list.first
    }

    /// Switch to an already-enabled ASCII keyboard layout (e.g. ABC) before synthesizing
    /// keystrokes so testmanagerd never sees a third-party IME as currentInputSource and
    /// never calls TISEnableInputSource (which triggers System Settings' IME consent sheet).
    func ensureASCIIKeyboardLayoutInputSource() {
        guard let current = TISCopyCurrentKeyboardInputSource()?.takeRetainedValue() else { return }
        let currentLayout = TISCopyCurrentKeyboardLayoutInputSource()?.takeRetainedValue()
        let matchesLayout = currentLayout.map { CFEqual(current, $0) } ?? true
        if Self.isSafeASCIIKeyboardLayout(current) && matchesLayout { return }
        if savedInputSourceBeforeTest == nil {
            savedInputSourceBeforeTest = current
        }
        guard let target = Self.selectableASCIIKeyboardLayout() else { return }
        guard TISSelectInputSource(target) == noErr else { return }
        _ = poll(timeout: 0.5, pollInterval: 0.02) {
            guard let now = TISCopyCurrentKeyboardInputSource()?.takeRetainedValue() else { return false }
            let nowLayout = TISCopyCurrentKeyboardLayoutInputSource()?.takeRetainedValue()
            return Self.isSafeASCIIKeyboardLayout(now) && (nowLayout.map { CFEqual(now, $0) } ?? true)
        }
    }

    func restoreInputSourceIfNeeded() {
        guard let saved = savedInputSourceBeforeTest else { return }
        savedInputSourceBeforeTest = nil
        guard Self.tisBoolProperty(saved, kTISPropertyInputSourceIsEnabled),
              Self.tisBoolProperty(saved, kTISPropertyInputSourceIsSelectCapable) else { return }
        // Select only — never call TISEnableInputSource.
        _ = TISSelectInputSource(saved)
    }

    @nonobjc func sendKey(_ element: XCUIElement, _ key: String, modifierFlags: XCUIElement.KeyModifierFlags = []) {
        ensureASCIIKeyboardLayoutInputSource()
        element.typeKey(key, modifierFlags: modifierFlags)
    }

    @nonobjc func sendKey(_ element: XCUIElement, _ key: XCUIKeyboardKey, modifierFlags: XCUIElement.KeyModifierFlags = []) {
        ensureASCIIKeyboardLayoutInputSource()
        element.typeKey(key, modifierFlags: modifierFlags)
    }

    func typeLiteralText(_ element: XCUIElement, _ value: String) {
        let pb = NSPasteboard.general
        let savedItems = (pb.pasteboardItems ?? []).map { item in item.types.compactMap { t in item.data(forType: t).map { (t, $0) } } }
        defer {
            pb.clearContents()
            let restored: [NSPasteboardItem] = savedItems.compactMap { pairs in
                guard !pairs.isEmpty else { return nil }
                let item = NSPasteboardItem()
                for (t, d) in pairs { item.setData(d, forType: t) }
                return item
            }
            if !restored.isEmpty { pb.writeObjects(restored) }
        }
        pb.clearContents(); pb.setString(value, forType: .string)
        sendKey(element, "v", modifierFlags: .command)
        if poll(timeout: 1.5, condition: { (element.value as? String)?.contains(value) == true }) { return }
        let editMenu = app.menuBarItems.matching(NSPredicate(format: "title IN %@", ["编辑", "Edit"])).firstMatch
        if editMenu.exists {
            editMenu.click()
            let pasteItem = editMenu.menuItems["paste:"].firstMatch
            if pasteItem.exists { pasteItem.click() }
        }
        wait("Field receives literal text \(value)", timeout: 5) { (element.value as? String)?.contains(value) == true }
    }

    func closeDrawer(closeLabel: String, markerText: String) {
        let closeBtn = buttonMatching(closeLabel)
        let ready = poll(timeout: 3.0) {
            guard closeBtn.exists && closeBtn.isEnabled else { return false }
            let frame = closeBtn.frame
            guard !frame.isEmpty && frame.origin.x.isFinite && frame.origin.y.isFinite else { return false }
            if !closeBtn.isHittable { self.dismissFloatingNotificationsIfPresent() }
            if closeBtn.isHittable { return true }
            let winFrame = self.screenshotWindow.frame
            return !winFrame.isEmpty && winFrame.contains(frame)
        }
        if ready {
            waitForElementFrameToSettle(closeBtn)
            clickElementCenter(closeBtn)
        } else {
            sendKey(app, .escape)
            if !poll(timeout: 1.0, condition: { !self.textExists(markerText) }) {
                // First Escape can be consumed by an open hover tooltip (layerEscape runs before shortcutFor).
                sendKey(app, .escape)
            }
        }
        wait("Drawer closes (\(markerText))", timeout: 10) { !self.textExists(markerText) }
        waitForElementFrameToSettle(contentScrollView, timeout: 1.5)
    }

    private func stabilizeScrollView(_ scroll: XCUIElement, in root: XCUIElement) -> XCUIElement {
        guard scroll.exists else { return scroll }
        let lbl = scroll.label
        guard !lbl.isEmpty else { return scroll }
        let byLabel = root.descendants(matching: .scrollView)
            .matching(NSPredicate(format: "label == %@", lbl)).firstMatch
        return byLabel.exists ? byLabel : scroll
    }

    func scrollContainer(for element: XCUIElement) -> XCUIElement? {
        guard element.exists else { return nil }
        let frame = element.frame
        let winFrame = screenshotWindow.frame
        let overlapsX: (CGRect) -> Bool = { vp in
            guard !vp.isEmpty else { return false }
            if !frame.isEmpty {
                if vp.minX <= frame.midX && frame.midX <= vp.maxX { return true }
                return frame.maxX > vp.minX && frame.minX < vp.maxX
            }
            return true
        }
        let openDialogs: [(XCUIElement, CGRect)] = app.dialogs.allElementsBoundByIndex.compactMap { d in
            guard d.exists else { return nil }
            let r = d.frame
            return r.isEmpty ? nil : (d, r)
        }
        if let (dialog, _) = openDialogs.last(where: { overlapsX($0.1) }) {
            let dialogScrolls: [(XCUIElement, CGRect)] = dialog.descendants(matching: .scrollView).allElementsBoundByIndex.compactMap { s in
                guard s.exists else { return nil }
                let r = s.frame
                guard r.height > 80 && overlapsX(r) else { return nil }
                return (s, r)
            }
            if let (mainScroll, _) = dialogScrolls.max(by: { $0.1.height < $1.1.height }) {
                return stabilizeScrollView(mainScroll, in: dialog)
            }
        }
        let windowScrolls: [(XCUIElement, CGRect)] = screenshotWindow.descendants(matching: .scrollView).allElementsBoundByIndex.compactMap { s in
            guard s.exists else { return nil }
            let r = s.frame
            guard !r.isEmpty && r.height > 80 && r.width > 80
                && (winFrame.isEmpty || winFrame.intersects(r)) else { return nil }
            return (s, r)
        }
        let columnExact = windowScrolls.filter {
            !frame.isEmpty && $0.1.minX <= frame.midX && frame.midX <= $0.1.maxX
        }
        if let (best, _) = columnExact.max(by: { $0.1.height < $1.1.height }) {
            return stabilizeScrollView(best, in: screenshotWindow)
        }
        let columnOverlap = windowScrolls.filter { overlapsX($0.1) }
        if let (best, _) = columnOverlap.max(by: { $0.1.height < $1.1.height }) {
            return stabilizeScrollView(best, in: screenshotWindow)
        }
        let fallback = contentScrollView
        return fallback.exists ? fallback : nil
    }

    func revealIfNeeded(_ element: XCUIElement) {
        guard let scroll = scrollContainer(for: element), scroll.exists, element.exists else { return }
        let initialViewport = scroll.frame, initialFrame = element.frame
        if initialFrame.isEmpty || initialViewport.isEmpty
            || initialFrame.maxX <= initialViewport.minX || initialFrame.minX >= initialViewport.maxX {
            return
        }
        let winFrame = screenshotWindow.frame
        let outsideViewport = initialFrame.minY >= initialViewport.maxY || initialFrame.maxY <= initialViewport.minY
        if outsideViewport && !winFrame.isEmpty && winFrame.contains(initialFrame) && element.isHittable {
            return
        }
        let offsets = [
            CGVector(dx: 0.5, dy: 0.5),
            CGVector(dx: 0.96, dy: 0.5),
            CGVector(dx: 0.04, dy: 0.5),
            CGVector(dx: 0.5, dy: 0.06),
            CGVector(dx: 0.5, dy: 0.94),
            CGVector(dx: 0.96, dy: 0.06),
            CGVector(dx: 0.96, dy: 0.94),
        ]
        var preferredOffsetIndex = 0
        for _ in 0..<12 {
            guard scroll.exists, element.exists else { return }
            let viewport = scroll.frame, frame = element.frame
            if frame.isEmpty || viewport.isEmpty || frame.maxX <= viewport.minX || frame.minX >= viewport.maxX { return }
            if frame.minY >= viewport.minY && frame.maxY <= viewport.maxY { return }
            let margin = min(96.0, max(24.0, (viewport.height - frame.height) / 4))
            let delta = (frame.maxY > viewport.maxY
                ? (viewport.maxY - frame.maxY - margin)
                : (viewport.minY - frame.minY + margin)).rounded(.awayFromZero)
            let usedIndex = scrollContainerSafely(
                scroll,
                viewport: viewport,
                deltaY: delta,
                offsets: offsets,
                startingAt: preferredOffsetIndex
            )
            RunLoop.current.run(until: Date().addingTimeInterval(0.15))
            if abs(element.frame.minY - frame.minY) < 0.5 {
                let nextIndex = usedIndex + 1
                if nextIndex < offsets.count {
                    preferredOffsetIndex = nextIndex
                    continue
                }
                return
            }
            preferredOffsetIndex = usedIndex
        }
    }

    private func scrollContainerSafely(
        _ scroll: XCUIElement,
        viewport: CGRect,
        deltaY: CGFloat,
        offsets: [CGVector],
        startingAt startIndex: Int
    ) -> Int {
        let blockers: [CGRect]
        if scroll.webViews.firstMatch.exists {
            blockers = scroll.webViews.allElementsBoundByIndex
                .filter { $0.exists && !$0.frame.isEmpty }
                .map { $0.frame.insetBy(dx: -8, dy: -8) }
        } else {
            blockers = []
        }
        let center = CGPoint(x: viewport.midX, y: viewport.midY)
        if startIndex == 0 && !blockers.contains(where: { $0.contains(center) }) {
            scroll.scroll(byDeltaX: 0, deltaY: deltaY)
            return 0
        }
        for idx in startIndex..<offsets.count {
            let offset = offsets[idx]
            let pt = CGPoint(x: viewport.minX + viewport.width * offset.dx, y: viewport.minY + viewport.height * offset.dy)
            if !blockers.contains(where: { $0.contains(pt) }) {
                scroll.coordinate(withNormalizedOffset: offset).scroll(byDeltaX: 0, deltaY: deltaY)
                return idx
            }
        }
        let fallbackIdx = max(0, offsets.count - 1)
        scroll.coordinate(withNormalizedOffset: offsets[fallbackIdx]).scroll(byDeltaX: 0, deltaY: deltaY)
        return fallbackIdx
    }

    func revealBeforeClick(_ element: XCUIElement) { revealIfNeeded(element) }

    func waitForHittableStable(
        _ element: XCUIElement,
        description: String,
        requireEnabled: Bool = true,
        reveal: Bool = true,
        timeout: TimeInterval,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        var lastFrame: CGRect?
        var stableIntervals = 0
        wait(description, timeout: timeout, pollInterval: 0.05, file: file, line: line) {
            if self.dismissSystemLocalNetworkPromptIfPresent() {
                lastFrame = nil; stableIntervals = 0; return false
            }
            guard element.exists else {
                lastFrame = nil; stableIntervals = 0; return false
            }
            if requireEnabled && !element.isEnabled {
                self.dismissFloatingNotificationsIfPresent()
                guard element.isEnabled else {
                    lastFrame = nil; stableIntervals = 0; return false
                }
            }
            let initial = element.frame
            guard !initial.isEmpty && initial.width > 1 && initial.height > 1
                && initial.origin.x.isFinite && initial.origin.y.isFinite
                && initial.width.isFinite && initial.height.isFinite else {
                lastFrame = nil; stableIntervals = 0; return false
            }
            let winFrame = self.screenshotWindow.frame
            let inWindow = !winFrame.isEmpty && winFrame.contains(initial)
            if reveal && (!inWindow || !element.isHittable) {
                self.revealIfNeeded(element)
            }
            if !element.isHittable {
                self.dismissFloatingNotificationsIfPresent()
            }
            guard element.exists && (!requireEnabled || element.isEnabled) && element.isHittable else {
                lastFrame = nil; stableIntervals = 0; return false
            }
            let current = element.frame
            guard !current.isEmpty && current.width > 1 && current.height > 1
                && current.origin.x.isFinite && current.origin.y.isFinite
                && current.width.isFinite && current.height.isFinite else {
                lastFrame = nil; stableIntervals = 0; return false
            }
            if let prev = lastFrame,
               abs(prev.minX - current.minX) < 0.5,
               abs(prev.minY - current.minY) < 0.5,
               abs(prev.width - current.width) < 0.5,
               abs(prev.height - current.height) < 0.5 {
                stableIntervals += 1
                if stableIntervals >= 2 { return true }
            } else {
                stableIntervals = 0
            }
            lastFrame = current
            return false
        }
    }

    func waitForElementFrameToSettle(
        _ element: XCUIElement,
        timeout: TimeInterval = 1.5,
        sampleInterval: TimeInterval = 0.06,
        tolerance: CGFloat = 0.5
    ) {
        let deadline = ProcessInfo.processInfo.systemUptime + timeout
        var lastFrame: CGRect?
        var stableIntervals = 0
        while ProcessInfo.processInfo.systemUptime < deadline {
            guard element.exists else { return }
            let frame = element.frame
            if frame.width > 1 && frame.height > 1
                && frame.origin.x.isFinite && frame.origin.y.isFinite
                && frame.width.isFinite && frame.height.isFinite {
                if let prev = lastFrame,
                   abs(frame.minX - prev.minX) < tolerance,
                   abs(frame.minY - prev.minY) < tolerance,
                   abs(frame.width - prev.width) < tolerance,
                   abs(frame.height - prev.height) < tolerance {
                    stableIntervals += 1
                    if stableIntervals >= 2 { return }
                } else {
                    stableIntervals = 0
                }
                lastFrame = frame
            } else {
                lastFrame = nil
                stableIntervals = 0
            }
            let remaining = deadline - ProcessInfo.processInfo.systemUptime
            if remaining <= 0 { break }
            RunLoop.current.run(until: Date().addingTimeInterval(min(sampleInterval, remaining)))
        }
    }

    func clickPopoverMenuItem(_ title: String, timeout: TimeInterval = 10) {
        if !clickOptionalPopoverMenuItem(title, timeout: timeout) {
            XCTFail("Menu item \(title) has non-empty frame")
        }
    }

    func clickOptionalPopoverMenuItem(_ title: String, timeout: TimeInterval = 5) -> Bool {
        let pred = NSPredicate(format: "title == %@ OR label == %@", title, title)
        let winMenu = mainWindow.menuItems.matching(pred).firstMatch
        let appMenu = app.menuItems.matching(pred).firstMatch
        let buttonItem = buttonMatching(title)
        var chosenMenu: XCUIElement?
        guard poll(timeout: timeout, condition: {
            if winMenu.exists && winMenu.isEnabled && winMenu.frame.width > 1 && winMenu.frame.height > 1 {
                chosenMenu = winMenu
                return true
            }
            if appMenu.exists && appMenu.isEnabled && appMenu.frame.width > 1 && appMenu.frame.height > 1 {
                chosenMenu = appMenu
                return true
            }
            if buttonItem.exists && buttonItem.isEnabled {
                if !buttonItem.isHittable { self.dismissFloatingNotificationsIfPresent() }
                return buttonItem.isHittable
            }
            return false
        }) else { return false }
        if let item = chosenMenu {
            // Wait for popover entrance animation (e.g. MotionMenu slide/squash) to settle
            // so the synthesized click does not land on an obsolete mid-animation frame.
            waitForElementFrameToSettle(item)
            item.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).click()
            if !poll(timeout: 0.6, condition: { !item.exists }) && item.exists && item.isEnabled {
                waitForElementFrameToSettle(item)
                item.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).click()
            }
        } else {
            waitForElementFrameToSettle(buttonItem)
            buttonItem.click()
        }
        return true
    }

    func clickFrameCenter(_ frame: CGRect, fallback element: XCUIElement? = nil) {
        let window = screenshotWindow
        let winFrame = window.frame
        if !frame.isEmpty && !winFrame.isEmpty
            && frame.origin.x.isFinite && frame.origin.y.isFinite
            && frame.width.isFinite && frame.height.isFinite
            && winFrame.contains(frame) {
            window.coordinate(withNormalizedOffset: .zero)
                .withOffset(CGVector(dx: frame.midX - winFrame.minX, dy: frame.midY - winFrame.minY))
                .click()
            return
        }
        element?.click()
    }

    func clickElementCenter(_ element: XCUIElement) {
        clickFrameCenter(element.frame, fallback: element)
    }

    func click(_ label: String, timeout: TimeInterval? = nil, file: StaticString = #filePath, line: UInt = #line) {
        let button = buttonMatching(label)
        waitForHittableStable(
            button,
            description: "Button \(label) exists, is enabled, and becomes hittable",
            requireEnabled: true,
            reveal: true,
            timeout: timeout ?? defaultClickTimeout,
            file: file,
            line: line
        )
        button.click()
    }

    func clickSectionSwitch(_ name: String, timeout: TimeInterval = 10, file: StaticString = #filePath, line: UInt = #line) {
        let titleOrLabel = NSPredicate(format: "title == %@ OR label == %@", name, name)
        let textPred = NSPredicate(format: "label == %@ OR value == %@", name, name)
        let candidates = [
            app.tabs.matching(titleOrLabel).firstMatch,
            app.buttons.matching(titleOrLabel).firstMatch,
            app.radioButtons.matching(titleOrLabel).firstMatch,
            app.otherElements.matching(titleOrLabel).firstMatch,
            app.staticTexts.matching(textPred).firstMatch,
        ]
        var target = candidates[0]
        wait("Section switch \(name) exists", timeout: timeout, file: file, line: line) {
            for candidate in candidates where candidate.exists {
                self.revealIfNeeded(candidate)
                if !candidate.isHittable { self.dismissFloatingNotificationsIfPresent() }
                if candidate.isHittable { target = candidate; return true }
            }
            return false
        }
        waitForElementFrameToSettle(target)
        target.click()
    }

    func isControlSelected(_ element: XCUIElement) -> Bool {
        guard element.exists else { return false }
        if element.isSelected { return true }
        if let num = element.value as? NSNumber, num.boolValue { return true }
        return String(describing: element.value ?? "") == "1"
    }

    @discardableResult
    func expectResponsive(
        _ description: @autoclosure () -> String,
        maxLatency: TimeInterval = 2.0,
        pollInterval: TimeInterval = 0.02,
        since startTime: TimeInterval? = nil,
        file: StaticString = #filePath,
        line: UInt = #line,
        condition: () -> Bool
    ) -> TimeInterval {
        let start = startTime ?? ProcessInfo.processInfo.systemUptime
        let remainingBudget = max(0, maxLatency - (ProcessInfo.processInfo.systemUptime - start))
        let matched = poll(timeout: remainingBudget, pollInterval: pollInterval, condition: condition)
        let elapsed = ProcessInfo.processInfo.systemUptime - start
        if !matched || elapsed > maxLatency {
            XCTFail(
                "\(description()) did not complete within \(String(format: "%.2fs", maxLatency)) (matched=\(matched), elapsed=\(String(format: "%.2fs", elapsed)))",
                file: file,
                line: line
            )
        }
        return elapsed
    }

    /// Click the center of `element` once it is hittable with a stable frame.
    /// Clicks the verified frame through the window instead of calling `element.click()`, which
    /// re-resolves the element during interruption handling and aborts the test if its AX node is
    /// momentarily invalid. Callers must still assert the effect so swallowed clicks keep failing.
    /// Returns the system uptime just before the click, for latency assertions.
    private func clickWhenStable(
        _ element: XCUIElement,
        label: String,
        reveal: Bool,
        timeout: TimeInterval,
        file: StaticString = #filePath,
        line: UInt = #line
    ) -> TimeInterval {
        var lastFrame: CGRect?
        var stableIntervals = 0
        wait("\(label) is hittable with stable frame", timeout: timeout, pollInterval: 0.05, file: file, line: line) {
            if self.dismissSystemLocalNetworkPromptIfPresent() { lastFrame = nil; stableIntervals = 0; return false }
            guard element.exists else { lastFrame = nil; stableIntervals = 0; return false }
            let frame = element.frame
            guard !frame.isEmpty && frame.origin.x.isFinite && frame.origin.y.isFinite else { lastFrame = nil; stableIntervals = 0; return false }
            let winFrame = self.mainWindow.frame
            let inWindow = !winFrame.isEmpty && winFrame.contains(frame)
            if reveal && (!inWindow || !element.isHittable) { self.revealBeforeClick(element) }
            if !element.isHittable { self.dismissFloatingNotificationsIfPresent() }
            guard element.exists && element.isHittable else { lastFrame = nil; stableIntervals = 0; return false }
            let current = element.frame
            guard !current.isEmpty && current.origin.x.isFinite && current.origin.y.isFinite else { lastFrame = nil; stableIntervals = 0; return false }
            if let prev = lastFrame,
               abs(prev.minX - current.minX) < 0.5,
               abs(prev.minY - current.minY) < 0.5,
               abs(prev.width - current.width) < 0.5,
               abs(prev.height - current.height) < 0.5 {
                stableIntervals += 1
                if stableIntervals >= 2 { lastFrame = current; return true }
            } else {
                stableIntervals = 0
            }
            lastFrame = current
            return false
        }
        let clickStartedAt = ProcessInfo.processInfo.systemUptime
        guard let target = lastFrame else { return clickStartedAt }
        clickFrameCenter(target, fallback: element)
        return clickStartedAt
    }

    @discardableResult
    func waitForTab(_ name: String, timeout: TimeInterval) -> XCUIElement {
        let pred = NSPredicate(format: "title == %@ OR label == %@", name, name)
        let tabEl = app.tabs.matching(pred).firstMatch, radioEl = app.radioButtons.matching(pred).firstMatch
        var found = tabEl
        wait("Missing tab: \(name)", timeout: timeout) {
            if self.dismissSystemLocalNetworkPromptIfPresent() { return false }
            if tabEl.exists { found = tabEl; return true }
            if radioEl.exists { found = radioEl; return true }
            return false
        }
        return found
    }

    func expectTab(_ name: String, timeout: TimeInterval = 5) { _ = waitForTab(name, timeout: timeout) }

    func selectTab(
        _ name: String,
        timeout: TimeInterval = 5,
        verifySelected: Bool = true,
        maxSwitchLatency: TimeInterval = 2.5,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        let tab = waitForTab(name, timeout: timeout)
        let clickStartedAt = clickWhenStable(tab, label: "Tab \(name)", reveal: true, timeout: timeout, file: file, line: line)
        if verifySelected {
            expectResponsive(
                "Tab '\(name)' selection after click (swallowed click or UI stall; value=\(String(describing: tab.value)), selected=\(tab.isSelected))",
                maxLatency: maxSwitchLatency,
                since: clickStartedAt,
                file: file,
                line: line
            ) {
                self.isControlSelected(tab)
            }
        }
    }

    @discardableResult
    func selectSegment(
        _ name: String,
        in scope: XCUIElement? = nil,
        reveal: Bool = false,
        timeout: TimeInterval = 5,
        verifySelected: Bool = true,
        maxSwitchLatency: TimeInterval = 2.0,
        file: StaticString = #filePath,
        line: UInt = #line
    ) -> XCUIElement {
        let root = scope ?? app!
        let pred = NSPredicate(format: "title == %@ OR label == %@", name, name)
        let candidates = [root.radioButtons.matching(pred).firstMatch, root.tabs.matching(pred).firstMatch, root.buttons.matching(pred).firstMatch]
        var found = candidates[0]
        var isSelectableRole = true
        wait("Missing segment: \(name)", timeout: timeout, file: file, line: line) {
            if self.dismissSystemLocalNetworkPromptIfPresent() { return false }
            for (idx, candidate) in candidates.enumerated() where candidate.exists {
                found = candidate
                isSelectableRole = idx < 2
                return true
            }
            return false
        }
        let clickStartedAt = clickWhenStable(found, label: "Segment \(name)", reveal: reveal, timeout: timeout, file: file, line: line)
        if verifySelected && isSelectableRole {
            expectResponsive(
                "Segment '\(name)' selection after click (swallowed click or UI stall; value=\(String(describing: found.value)), selected=\(found.isSelected))",
                maxLatency: maxSwitchLatency,
                since: clickStartedAt,
                file: file,
                line: line
            ) {
                self.isControlSelected(found)
            }
        }
        return found
    }

    func switchWorkspace(_ name: String, timeout: TimeInterval = 5) { _ = selectSegment(name, timeout: timeout) }

    func scrollItemIntoList(_ item: XCUIElement, in list: XCUIElement, maxScrolls: Int = 12) {
        for _ in 0..<maxScrolls {
            let viewport = list.frame, frame = item.frame
            if frame.isEmpty || viewport.isEmpty { return }
            if frame.minY >= viewport.minY - 1 && frame.maxY <= viewport.maxY + 1 {
                item.hover()
                RunLoop.current.run(until: Date().addingTimeInterval(0.05))
                let sv = list.frame, sf = item.frame
                if !sf.isEmpty && sf.minY >= sv.minY - 1 && sf.maxY <= sv.maxY + 1 { return }
            }
            list.scroll(byDeltaX: 0, deltaY: frame.midY < viewport.midY ? viewport.height / 2 : -viewport.height / 2)
        }
    }

    @discardableResult
    func selectPopUpMatchingOption(
        menuLabel: String, predicate: NSPredicate, textPredicate: NSPredicate? = nil,
        timeout: TimeInterval = 20, closeDescription: String? = nil, assertNonEmptyLabel: Bool = true
    ) -> (matchedRow: Bool, label: String) {
        let menu = app.popUpButtons[menuLabel].firstMatch
        waitForHittableStable(menu, description: "Menu \(menuLabel) exists and is enabled", requireEnabled: true, reveal: true, timeout: timeout)
        let list = app.scrollViews[menuLabel].firstMatch
        if !list.exists { menu.click() }
        if !poll(timeout: 2.0, condition: { list.exists }) && !list.exists {
            waitForElementFrameToSettle(menu)
            menu.click()
        }
        expectExists(list, timeout: 10)
        RunLoop.current.run(until: Date().addingTimeInterval(0.35))
        let rowItem = list.tableRows.matching(predicate).firstMatch
        let textItem = list.staticTexts.matching(textPredicate ?? predicate).firstMatch
        var item = rowItem; var matchedRow = true
        wait("Menu \(menuLabel) option matching \(predicate) exists", timeout: 10) {
            if rowItem.exists { item = rowItem; matchedRow = true; return true }
            if textItem.exists { item = textItem; matchedRow = false; return true }
            return false
        }
        scrollItemIntoList(item, in: list)
        waitForElementFrameToSettle(item)
        let pickedLabel = matchedRow
            ? (item.label.isEmpty ? item.title : item.label)
            : (item.label.isEmpty ? String(describing: item.value ?? "") : item.label)
        if assertNonEmptyLabel {
            XCTAssertFalse(pickedLabel.isEmpty, "Selected option in \(menuLabel) must expose a non-empty label")
        }
        item.click()
        wait(closeDescription ?? "Menu \(menuLabel) closes", timeout: 5) { !list.exists }
        return (matchedRow, pickedLabel)
    }

    func chooseMenuOption(menuLabel: String, exactItem: String, timeout: TimeInterval = 20) {
        let pred = NSPredicate(format: "label == %@ OR title == %@", exactItem, exactItem)
        _ = selectPopUpMatchingOption(menuLabel: menuLabel, predicate: pred, timeout: timeout)
        let menu = app.popUpButtons[menuLabel].firstMatch
        wait("Menu \(menuLabel) reflects \(exactItem)", timeout: 5) { menu.exists && String(describing: menu.value ?? "") == exactItem }
    }

    func chooseMenuPrefixOption(
        menuLabel: String, prefix: String, excluding: String? = nil,
        expectedBackendBadge: ((String) -> String?)? = nil, timeout: TimeInterval = 20
    ) {
        let bracketPrefix = "] " + prefix
        let pred: NSPredicate
        if let excluding, !excluding.isEmpty {
            let bracketExcl = "] " + excluding
            pred = NSPredicate(
                format: "((label BEGINSWITH %@ OR (label BEGINSWITH '[' AND label CONTAINS %@)) AND label != %@ AND NOT (label ENDSWITH %@)) OR ((title BEGINSWITH %@ OR (title BEGINSWITH '[' AND title CONTAINS %@)) AND title != %@ AND NOT (title ENDSWITH %@))",
                prefix, bracketPrefix, excluding, bracketExcl, prefix, bracketPrefix, excluding, bracketExcl
            )
        } else {
            pred = NSPredicate(
                format: "label BEGINSWITH %@ OR (label BEGINSWITH '[' AND label CONTAINS %@) OR title BEGINSWITH %@ OR (title BEGINSWITH '[' AND title CONTAINS %@)",
                prefix, bracketPrefix, prefix, bracketPrefix
            )
        }
        let picked = selectPopUpMatchingOption(menuLabel: menuLabel, predicate: pred, timeout: timeout)
        let strippedDisplay: String = (picked.matchedRow && picked.label.hasPrefix("["))
            ? (picked.label.range(of: "] ").map { String(picked.label[$0.upperBound...]) } ?? picked.label)
            : picked.label
        XCTAssertTrue(strippedDisplay.hasPrefix(prefix), "Expected \(prefix)... display text in \(menuLabel), got \(strippedDisplay)")
        let expectedValue = expectedBackendBadge?(strippedDisplay).map { "[\($0)] \(strippedDisplay)" } ?? strippedDisplay
        if picked.matchedRow {
            XCTAssertEqual(picked.label, expectedValue, "Expected popup row label \(expectedValue) in \(menuLabel), got \(picked.label)")
        }
        if let excluding, !excluding.isEmpty {
            XCTAssertTrue(
                strippedDisplay != excluding && expectedValue != excluding && !expectedValue.hasSuffix("] \(excluding)"),
                "Excluded option \(excluding) must not be selected in \(menuLabel): \(expectedValue)"
            )
        }
        let menu = app.popUpButtons[menuLabel].firstMatch
        wait("Menu \(menuLabel) reflects \(expectedValue)", timeout: 5) { menu.exists && String(describing: menu.value ?? "") == expectedValue }
    }

    func waitForManagedServiceRunning(label: String, timeout: TimeInterval) {
        let sidebarBtn = buttonMatching("服务运行中"), engineBtn = buttonMatching("引擎 · 运行中")
        wait("Managed \(label) service reaches running state", timeout: timeout) {
            if self.textExists("受管服务启动失败") || self.textExists("服务意外退出") || self.textExists("服务启动失败") {
                XCTFail("Managed \(label) service failed to start")
                return true
            }
            return (sidebarBtn.exists || engineBtn.exists || self.anyTextContains("服务运行中"))
                && !self.textExists("启动中") && !self.anyTextContains("服务启动中")
        }
    }

    // Exact top-level i18n key namespaces matching smoke_common.I18N_KEY_PREFIXES
    // and studio/internal/l10n/locales/*/*.json (pinned by test_smoke_cross_os.py).
    static let i18nKeyPrefixes: [String] = [
        "agent_bench", "app", "benchmarks", "browse", "chart", "chat", "client",
        "common", "community", "core", "dashboard", "desktop", "detail", "dev",
        "device", "downloads", "engine", "engines", "env", "err", "feedback",
        "library", "models", "nav", "nodes", "notif", "onboarding", "overview",
        "reports", "services", "settings", "share_card", "shell", "sidebar",
        "sweep", "tray", "update", "workspace",
    ]

    static let nonKeyTwoSegmentSuffixes: Set<String> = [
        "json", "jsonl", "yaml", "yml", "toml", "txt", "log", "md", "exe", "dmg",
        "pkg", "deb", "rpm", "zip", "gz", "tar", "png", "ico", "icns", "go", "py",
        "sh", "ps1", "bat", "dll", "so", "dylib", "cpp", "hpp", "com", "org", "io",
        "net", "cn", "ai",
    ]

    private static let i18nKeyPrefixSet: Set<String> = Set(i18nKeyPrefixes)
    private static let i18nURLRegex = try! NSRegularExpression(
        pattern: "(?:https?|file|inferyard)://\\S+",
        options: [.caseInsensitive]
    )
    private static let i18nTokenRegex = try! NSRegularExpression(
        pattern: "(?<![A-Za-z0-9_./\\\\@-])([a-z][a-z0-9_]*(?:\\.[a-z][a-z0-9_]*)+)(?![A-Za-z0-9_./\\\\@-])"
    )
    private static let textValueElementTypes: Set<XCUIElement.ElementType> = [
        .staticText, .textField, .textView, .searchField, .comboBox, .popUpButton,
    ]

    static func findLeakedI18nKeys(in texts: [String]) -> [String] {
        var seen = Set<String>()
        var leaked: [String] = []
        for raw in texts {
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            if trimmed.isEmpty { continue }
            let fullRange = NSRange(trimmed.startIndex..<trimmed.endIndex, in: trimmed)
            let cleaned = i18nURLRegex.stringByReplacingMatches(in: trimmed, range: fullRange, withTemplate: " ")
            let cleanedRange = NSRange(cleaned.startIndex..<cleaned.endIndex, in: cleaned)
            for match in i18nTokenRegex.matches(in: cleaned, range: cleanedRange) {
                guard let tokenRange = Range(match.range(at: 1), in: cleaned) else { continue }
                let candidate = String(cleaned[tokenRange])
                let parts = candidate.split(separator: ".").map(String.init)
                guard let head = parts.first, i18nKeyPrefixSet.contains(head) else { continue }
                if parts.count == 2 && nonKeyTwoSegmentSuffixes.contains(parts[1]) { continue }
                if seen.insert(candidate).inserted {
                    leaked.append(candidate)
                }
            }
        }
        return leaked
    }

    func collectVisibleAccessibilityTexts(from root: XCUIElement, maxNodes: Int = 4096) -> [String] {
        var snapshot: XCUIElementSnapshot?
        for attempt in 0..<2 {
            if let snap = try? root.snapshot() {
                snapshot = snap
                break
            }
            if attempt == 0 {
                RunLoop.current.run(until: Date().addingTimeInterval(0.1))
            }
        }
        if let snapshot {
            var texts: [String] = []
            var queue: [XCUIElementSnapshot] = [snapshot]
            var index = 0
            while index < queue.count && index < maxNodes {
                let node = queue[index]
                index += 1
                if !node.label.isEmpty { texts.append(node.label) }
                if !node.title.isEmpty { texts.append(node.title) }
                if let placeholder = node.placeholderValue, !placeholder.isEmpty {
                    texts.append(placeholder)
                }
                if Self.textValueElementTypes.contains(node.elementType),
                   let value = node.value as? String, !value.isEmpty {
                    texts.append(value)
                }
                let remaining = maxNodes - queue.count
                if remaining > 0 {
                    let children = node.children
                    if children.count <= remaining {
                        queue.append(contentsOf: children)
                    } else {
                        queue.append(contentsOf: children.prefix(remaining))
                    }
                }
            }
            return texts
        }
        let prefixGroup = Self.i18nKeyPrefixes.joined(separator: "|")
        let candidatePattern = "(?s).*(?<![A-Za-z0-9_./\\\\@-])(?:\(prefixGroup))\\.[a-z][a-z0-9_]*(?:\\.[a-z][a-z0-9_]*)*(?![A-Za-z0-9_./\\\\@-]).*"
        let pred = NSPredicate(format: "label MATCHES %@ OR title MATCHES %@", candidatePattern, candidatePattern)
        return root.descendants(matching: .any).matching(pred).allElementsBoundByIndex.flatMap { el -> [String] in
            guard el.exists else { return [] }
            return [el.label, el.title].filter { !$0.isEmpty }
        }
    }

    func assertNoLeakedI18nKeys(page: String, file: StaticString = #filePath, line: UInt = #line) {
        let texts = collectVisibleAccessibilityTexts(from: screenshotWindow)
        let leaked = Self.findLeakedI18nKeys(in: texts)
        XCTAssertTrue(
            leaked.isEmpty,
            "Leaked i18n keys on \(page): \(leaked.joined(separator: ", "))",
            file: file,
            line: line
        )
    }

    @discardableResult
    func selectTabMatchingPrefix(
        _ prefix: String,
        timeout: TimeInterval = 10,
        verifySelected: Bool = true,
        maxSwitchLatency: TimeInterval = 2.5,
        file: StaticString = #filePath,
        line: UInt = #line
    ) -> XCUIElement {
        let countedPrefix = "\(prefix) ("
        let pred = NSPredicate(
            format: "title == %@ OR label == %@ OR title BEGINSWITH %@ OR label BEGINSWITH %@",
            prefix, prefix, countedPrefix, countedPrefix
        )
        let tabEl = app.tabs.matching(pred).firstMatch
        let radioEl = app.radioButtons.matching(pred).firstMatch
        var found = tabEl
        wait("Missing tab starting with: \(prefix)", timeout: timeout, file: file, line: line) {
            if self.dismissSystemLocalNetworkPromptIfPresent() { return false }
            if tabEl.exists { found = tabEl; return true }
            if radioEl.exists { found = radioEl; return true }
            return false
        }
        let clickStartedAt = clickWhenStable(found, label: "Tab \(prefix)", reveal: true, timeout: timeout, file: file, line: line)
        if verifySelected {
            expectResponsive(
                "Tab '\(prefix)' selection after click (value=\(String(describing: found.value)), selected=\(found.isSelected))",
                maxLatency: maxSwitchLatency,
                since: clickStartedAt,
                file: file,
                line: line
            ) {
                self.isControlSelected(found)
            }
        }
        return found
    }

    @discardableResult
    func resizeMainWindow(
        toWidth targetWidth: CGFloat,
        tolerance: CGFloat = 30,
        maxAttempts: Int = 3
    ) -> CGFloat {
        app.activate()
        let window = screenshotWindow
        guard window.exists else { return 0 }
        waitForElementFrameToSettle(window)
        let initialFrame = window.frame
        if abs(initialFrame.width - targetWidth) <= tolerance {
            return initialFrame.width
        }
        if let targetPID = resolveLaunchedAppPID() {
            let axApp = AXUIElementCreateApplication(targetPID)
            var windowsRef: CFTypeRef?
            if AXUIElementCopyAttributeValue(axApp, kAXWindowsAttribute as CFString, &windowsRef) == .success,
               let axWindows = windowsRef as? [AXUIElement],
               let axWin = axWindows.first {
                var newSize = CGSize(width: targetWidth, height: initialFrame.height)
                if let axSize = AXValueCreate(.cgSize, &newSize),
                   AXUIElementSetAttributeValue(axWin, kAXSizeAttribute as CFString, axSize) == .success {
                    RunLoop.current.run(until: Date().addingTimeInterval(0.35))
                    waitForElementFrameToSettle(window)
                    let updatedWidth = window.frame.width
                    if abs(updatedWidth - targetWidth) <= tolerance {
                        return updatedWidth
                    }
                }
            }
        }
        let edgeOffsets: [CGFloat] = [1, 0, -1]
        for attempt in 0..<maxAttempts {
            let frame = window.frame
            if abs(frame.width - targetWidth) <= tolerance {
                return frame.width
            }
            let deltaX = targetWidth - frame.width
            let edgeOffset = edgeOffsets[attempt % edgeOffsets.count]
            let startX = frame.width + edgeOffset
            let midY = max(80, frame.height * 0.5)
            let start = window.coordinate(withNormalizedOffset: .zero)
                .withOffset(CGVector(dx: startX, dy: midY))
            let end = window.coordinate(withNormalizedOffset: .zero)
                .withOffset(CGVector(dx: startX + deltaX, dy: midY))
            start.hover()
            RunLoop.current.run(until: Date().addingTimeInterval(0.1))
            start.click(forDuration: 0.08, thenDragTo: end)
            RunLoop.current.run(until: Date().addingTimeInterval(0.35))
            waitForElementFrameToSettle(window)
        }
        return window.frame.width
    }

    private func resolveLaunchedAppPID() -> pid_t? {
        let running = NSWorkspace.shared.runningApplications
        if let targetURL = launchedAppURL?.resolvingSymlinksInPath().standardizedFileURL {
            if let matched = running.first(where: {
                $0.bundleURL?.resolvingSymlinksInPath().standardizedFileURL == targetURL
            }) {
                return matched.processIdentifier
            }
            if let bid = Bundle(url: targetURL)?.bundleIdentifier,
               let matched = running.first(where: { $0.bundleIdentifier == bid }) {
                return matched.processIdentifier
            }
        }
        return running.first(where: {
            $0.isActive && ($0.localizedName == "InferYard Studio" || ($0.bundleIdentifier?.contains("inferyard") ?? false))
        })?.processIdentifier
    }
}
