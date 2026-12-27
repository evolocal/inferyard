import Foundation
import XCTest

@MainActor
final class RemoteNodeLoopbackUITests: StudioUITestCase {
    private static let remoteDisplayName = "Loopback-Test-Node"
    private static let renamedDisplayName = "Loopback-Renamed-Node"
    private static let stagedModelFilename = "Remote-Demo-Q4_K_M.gguf"
    private static let remoteChatReply = "Remote loopback OK"
    private static let stagedEngineRelease = "prism-b10743-adfffbe"
    private static let defaultHubPort = 48860

    private var ctrlBaseURL: URL?

    override var failureScreenshotName: String { "Failed remote node loopback window" }

    override func setUpWithError() throws {
        try launchStudioApp(
            appEnvKey: "INFERYARD_REMOTE_UI_APP", homeEnvKey: "INFERYARD_REMOTE_UI_HOME",
            skipReason: "Remote node loopback UI E2E requires run_remote_node.py",
            hostLockDirEnvKey: "INFERYARD_HOST_LOCK_DIR", activate: true, windowTimeout: 20
        )
    }

    override func tearDownWithError() throws {
        defer { stopRemoteControllerProcesses() }
        try super.tearDownWithError()
    }

    func testRemoteNodeLoopbackFullLifecycle() throws {
        ctrlBaseURL = try loadControllerBaseURL()

        // 1-2. Open Pairing modal and parse live 6-digit code + Hub port.
        let (pairCode, hubPort) = openPairingModalAndParseCodeAndPort()
        keepScreenshot("01-pairing-modal-active")

        // 3. Start unsandboxed `inferyardd node join` via host loopback controller.
        try postController("/join", payload: ["pair_code": pairCode, "hub_port": hubPort])

        // 4. Confirm incoming pairing card, set custom display name, approve, wait for exit 0.
        approveIncomingPairing()
        keepScreenshot("02-pairing-approved")

        // 5. Start unsandboxed `inferyardd node connect` via host loopback controller.
        try postController("/connect", payload: ["hub_port": hubPort])

        // 6-12. Full remote lifecycle: switcher, config, engines, models, services/tunnel/chat/logs, rename, remove.
        waitRemoteNodeOnlineAndSelect()
        keepScreenshot("03-remote-node-online")
        verifyRemoteNodeConfigDrawer()
        verifyRemoteEnginesPage()
        verifyRemoteModelsPageAndAddDirCancel()
        verifyRemoteServiceTunnelChatAndLogsLifecycle()
        verifyPostPairingRename()
        switchToLocalAndRemoveRemoteNode(displayName: Self.renamedDisplayName)
    }

    // MARK: - Steps

    private func openPairingModalAndParseCodeAndPort() -> (code: String, hubPort: Int) {
        let addButton = app.buttons["添加远端机器"].firstMatch
        expectExists(addButton, timeout: 15)
        wait("Add remote node button enabled", timeout: 10) {
            if !addButton.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return addButton.isEnabled && addButton.isHittable
        }
        addButton.click()

        let waitingElem = app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH %@", "正在等待新机器连入 · 配对码 ")).firstMatch
        expectExists(waitingElem, timeout: 15)
        let waitingText = elementText(waitingElem)
        guard let code = extractSixDigitCode(from: waitingText) else {
            XCTFail("Could not parse 6-digit pairing code from '\(waitingText)'")
            return ("", Self.defaultHubPort)
        }

        let cliCmdElem = app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH %@", "inferyardd node join ")).firstMatch
        expectExists(cliCmdElem, timeout: 10)
        var hubPort = extractHubPortFromCLI(elementText(cliCmdElem))

        dismissFloatingNotificationsIfPresent()
        _ = selectSegment("首次安装 / 跨网段", timeout: 10, maxSwitchLatency: 1.5)
        let curlCmdElem = app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH %@", "curl -fsSL http://")).firstMatch
        expectResponsive("Install mode curl command appears after clicking 首次安装 / 跨网段", maxLatency: 1.5) {
            curlCmdElem.exists
        }
        let parsedPort = extractPortFromHTTPURL(elementText(curlCmdElem))
        XCTAssertNotNil(parsedPort, "Install mode command must expose live hub port: \(elementText(curlCmdElem))")
        if let parsedPort { hubPort = parsedPort }

        // Verify local OS toggle and cross-mode round-trip respond on first click without stalls.
        _ = selectSegment("Windows", timeout: 10, maxSwitchLatency: 1.5)
        let winCmdElem = app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH %@", "irm http://")).firstMatch
        expectResponsive("Windows PowerShell install command appears", maxLatency: 1.5) { winCmdElem.exists }
        _ = selectSegment("macOS / Linux", timeout: 10, maxSwitchLatency: 1.5)
        expectResponsive("Unix curl install command restores", maxLatency: 1.5) { curlCmdElem.exists }
        _ = selectSegment("跨网互联", timeout: 10, maxSwitchLatency: 1.5)
        _ = selectSegment("首次安装 / 跨网段", timeout: 10, maxSwitchLatency: 1.5)
        expectResponsive("Install mode curl command restores after tsnet round-trip", maxLatency: 1.5) { curlCmdElem.exists }
        return (code, hubPort ?? Self.defaultHubPort)
    }

    private func approveIncomingPairing() {
        let approveBtn = buttonMatching("确认接入并进入该机器")
        wait("Pairing confirmation card appears", timeout: 25) {
            let st = self.controllerStatus(name: "join")
            if !st.running, let code = st.exitCode, code != 0 {
                XCTFail("inferyardd node join exited early (\(code)):\n\(st.logTail)")
                return true
            }
            return approveBtn.exists && approveBtn.isEnabled
        }
        expectTextContaining("来源地址：", timeout: 5)

        let nameField = pairingDisplayNameField()
        expectExists(nameField, timeout: 10)
        wait("Pairing display name field hittable", timeout: 10) {
            if !nameField.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return nameField.isHittable
        }
        nameField.click()
        sendKey(nameField, "a", modifierFlags: .command)
        sendKey(nameField, .delete)
        typeLiteralText(nameField, Self.remoteDisplayName)
        wait("Pairing display name reflects \(Self.remoteDisplayName)", timeout: 5) {
            (nameField.value as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) == Self.remoteDisplayName
        }

        click("确认接入并进入该机器", timeout: 15)
        wait("inferyardd node join exits after approval", timeout: 20) {
            !self.controllerStatus(name: "join").running
        }
        let joinFinal = controllerStatus(name: "join")
        XCTAssertEqual(joinFinal.exitCode, 0, "inferyardd node join failed:\n\(joinFinal.logTail)")
        wait("Pairing modal dismisses after approval", timeout: 15) {
            !approveBtn.exists && !self.anyTextContains("来源地址：")
        }
    }

    private func waitRemoteNodeOnlineAndSelect() {
        openNodeSwitcherPopover()
        let switchRemoteBtn = buttonMatching("切换至此机器 · \(Self.remoteDisplayName)")
        wait("Remote node \(Self.remoteDisplayName) comes online", timeout: 35) {
            let st = self.controllerStatus(name: "connect")
            if !st.running {
                XCTFail("inferyardd node connect exited (\(st.exitCode.map(String.init) ?? "nil")):\n\(st.logTail)")
                return true
            }
            return switchRemoteBtn.exists && self.textExists("2/2 在线")
        }
        wait("Remote node switcher row hittable", timeout: 10) { switchRemoteBtn.isHittable }
        switchRemoteBtn.click()
        wait("Node Switcher activates \(Self.remoteDisplayName)", timeout: 15) {
            !self.textExists("已接入机器")
                && String(describing: self.app.popUpButtons["可用机器"].firstMatch.value ?? "") == Self.remoteDisplayName
        }
    }

    private func verifyRemoteNodeConfigDrawer() {
        click("当前机器配置", timeout: 15)
        expectText("\(Self.remoteDisplayName) · 机器配置", timeout: 15)
        expectText("下载目录", timeout: 10)
        expectText("连接与运行环境", timeout: 10)
        wait("Remote hardware snapshot loads in Node Config Drawer", timeout: 25) {
            self.textExists("处理器") && self.textExists("系统内存")
        }
        RunLoop.current.run(until: Date().addingTimeInterval(0.7))
        keepScreenshot("04-node-config-drawer")
        closeDrawer(closeLabel: "关闭", markerText: "连接与运行环境")
    }

    private func verifyRemoteEnginesPage() {
        click("引擎", timeout: 15)
        expectText("已安装的引擎", timeout: 20)
        expectTextContaining("可安装引擎 · 适配 ", timeout: 15)
        // Remote nodes omit local eligibility badges (`!st.isRemote` in engine_group_rows.go)
        // and display the scanned llama.cpp row with version/managed metadata and binary path.
        wait("Remote Engines page shows staged fake llama.cpp", timeout: 30) {
            self.anyTextContains("llama.cpp")
                && (self.anyTextContains(Self.stagedEngineRelease) || self.anyTextContains("b10743") || self.anyTextContains("llama-cpp-fake"))
                && self.anyTextContains("受管")
                && !self.textExists("尚未发现可用引擎。") && !self.textExists("不可用")
        }
        keepScreenshot("05-remote-engines")
    }

    private func verifyRemoteModelsPageAndAddDirCancel() {
        click("模型", timeout: 15)
        selectTab("已安装", timeout: 15)
        expectText("已安装的模型", timeout: 20)
        expectInstalledModelCard(title: Self.stagedModelFilename, format: "GGUF", timeout: 25)
        keepScreenshot("06-remote-models-installed")

        click("添加远端模型目录", timeout: 15)
        let dialogTitle = "在 \(Self.remoteDisplayName) 上添加模型目录"
        expectText(dialogTitle, timeout: 10)
        expectText("远端目录路径", timeout: 10)
        keepScreenshot("07-add-remote-model-dir-dialog")
        click("取消", timeout: 10)
        wait("Add Remote Model Directory dialog closes", timeout: 10) { !self.textExists(dialogTitle) }
    }

    private func verifyRemoteServiceTunnelChatAndLogsLifecycle() {
        click("服务与应用", timeout: 15)
        expectText("受管服务", timeout: 15)
        click("启动模型", timeout: 20)
        expectText("启动模型服务", timeout: 10)

        let startServiceBtn = buttonMatching("启动服务")
        wait("Start Service button enabled", timeout: 20) { startServiceBtn.exists && startServiceBtn.isEnabled }
        click("启动服务", timeout: 15)

        wait("Remote fake llama.cpp service reaches running state", timeout: 60) {
            if self.textExists("受管服务启动失败") || self.textExists("服务意外退出") || self.textExists("服务启动失败") {
                XCTFail("Remote fake service failed to start")
                return true
            }
            let tunnelVisible = self.textExists("映射到本地端口")
                || self.app.checkBoxes["映射到本地端口"].firstMatch.exists
                || self.app.switches["映射到本地端口"].firstMatch.exists
            return self.textExists("运行中") && tunnelVisible && !self.textExists("启动中")
        }
        keepScreenshot("08-remote-service-running")

        // Toggle Port Tunnel ON and verify real HTTP connectivity + live Chat over the mapped tunnel.
        togglePortTunnelSwitch(expectedOn: true)
        wait("Port Tunnel activates with loopback URL and footer status", timeout: 20) {
            self.anyTextContains("http://127.0.0.1:") && self.sidebarTunnelButton().exists
        }
        verifyServiceConnectivity(
            label: "remote tunneled llama.cpp",
            screenshotName: "08b-remote-tunnel-connectivity",
            timeout: 45
        )
        verifyRemoteTunneledChat()

        // Open Remote Service Log Dialog via overflow menu ("更多" -> "日志") & strictly verify log line.
        let moreBtn = app.buttons.matching(
            NSPredicate(format: "label == %@ OR title == %@ OR label BEGINSWITH %@ OR title BEGINSWITH %@",
                        "更多", "更多", "更多 · ", "更多 · ")
        ).firstMatch
        waitForHittableStable(moreBtn, description: "Service More button hittable", requireEnabled: true, reveal: true, timeout: 10)
        moreBtn.click()
        clickPopoverMenuItem("日志", timeout: 10)

        let copyLogBtn = buttonMatching("复制")
        wait("Remote Service Log dialog loads fake llama-server logs", timeout: 15) {
            copyLogBtn.exists && self.anyTextContains("fake llama-server listening")
        }
        keepScreenshot("10-remote-service-log-dialog")
        click("关闭", timeout: 10)
        wait("Remote Service Log dialog closes", timeout: 10) { !copyLogBtn.exists }

        // Open footer Port Tunnels popover and click "关闭映射" inside the popover to close the tunnel.
        let tunnelFooterBtn = sidebarTunnelButton()
        waitForHittableStable(tunnelFooterBtn, description: "Footer Port Tunnels button hittable", requireEnabled: true, reveal: false, timeout: 10)
        tunnelFooterBtn.click()
        expectText("本地映射端口", timeout: 10)
        let closeTunnelBtn = buttonMatching("关闭映射 · \(Self.stagedModelFilename)")
        wait("Port Tunnels popover lists active tunnel and Close Tunnel button", timeout: 10) {
            self.anyTextContains("\(Self.remoteDisplayName) · ")
                && self.anyTextContains("http://127.0.0.1:")
                && closeTunnelBtn.exists
                && closeTunnelBtn.isEnabled
        }
        keepScreenshot("09-port-tunnels-popover")
        waitForHittableStable(closeTunnelBtn, description: "Close Tunnel button inside popover is hittable", requireEnabled: true, reveal: false, timeout: 10)
        closeTunnelBtn.click()

        let loopbackURLText = mainWindow.staticTexts.matching(
            NSPredicate(format: "label CONTAINS[c] %@ OR value CONTAINS[c] %@", "http://127.0.0.1:", "http://127.0.0.1:")
        ).firstMatch
        wait("Port Tunnel closes cleanly from footer popover", timeout: 20) {
            !self.sidebarTunnelButton().exists && !self.textExists("本地映射端口") && !loopbackURLText.exists
        }
        stopManagedService(label: "remote llama.cpp", timeout: 30)
        keepScreenshot("11-remote-service-stopped")
    }

    private func verifyRemoteTunneledChat() {
        let chatNav = buttonMatching("对话")
        wait("Chat nav item appears for tunneled remote service", timeout: 20) {
            chatNav.exists && chatNav.isEnabled
        }
        click("对话", timeout: 15)
        clickSectionSwitch("润色邮件与沟通文案", timeout: 15)
        wait("Remote tunneled Chat receives streamed reply", timeout: 45) {
            self.anyTextContains(Self.remoteChatReply) && self.descendantStartingWith("已折叠思考").exists
        }
        keepScreenshot("08c-remote-chat-streamed")
        click("服务与应用", timeout: 15)
        expectText("受管服务", timeout: 15)
    }

    private func verifyPostPairingRename() {
        click("当前机器配置", timeout: 15)
        expectText("\(Self.remoteDisplayName) · 机器配置", timeout: 15)

        let renameField = app.textFields.matching(NSPredicate(
            format: "label == %@ OR title == %@ OR placeholderValue == %@", "显示名称", "显示名称", "用于在侧边栏区分此机器"
        )).firstMatch
        waitForHittableStable(renameField, description: "Remote node rename field is hittable", requireEnabled: true, reveal: true, timeout: 10)
        renameField.click()
        sendKey(renameField, "a", modifierFlags: .command)
        sendKey(renameField, .delete)
        typeLiteralText(renameField, Self.renamedDisplayName)
        click("保存名称", timeout: 15)
        expectText("\(Self.renamedDisplayName) · 机器配置", timeout: 15)
        dismissFloatingNotificationsIfPresent()
        keepScreenshot("11b-remote-node-renamed")
        closeDrawer(closeLabel: "关闭", markerText: "连接与运行环境")

        wait("Node Switcher reflects renamed node \(Self.renamedDisplayName)", timeout: 15) {
            String(describing: self.app.popUpButtons["可用机器"].firstMatch.value ?? "") == Self.renamedDisplayName
        }
    }

    private func switchToLocalAndRemoveRemoteNode(displayName: String) {
        openNodeSwitcherPopover()
        expectExists(buttonMatching("切换至此机器 · \(displayName)"), timeout: 10)
        XCTAssertFalse(
            buttonMatching("切换至此机器 · \(Self.remoteDisplayName)").exists,
            "Old display name \(Self.remoteDisplayName) must be replaced by \(displayName)"
        )
        let localBtn = localNodeSwitchButton(excluding: displayName)
        expectExists(localBtn, timeout: 10)
        wait("Local node row hittable", timeout: 10) { localBtn.isHittable }
        localBtn.click()
        wait("Active node switches back to local", timeout: 15) {
            !self.textExists("已接入机器")
                && String(describing: self.app.popUpButtons["可用机器"].firstMatch.value ?? "") != displayName
        }

        openNodeSwitcherPopover()
        let removeBtn = buttonMatching("移除机器 · \(displayName)")
        expectExists(removeBtn, timeout: 10)
        wait("Remove remote node button hittable", timeout: 10) { removeBtn.isHittable }
        removeBtn.click()

        expectText("移除目标机器", timeout: 10)
        expectText(displayName, timeout: 5)
        keepScreenshot("12-remove-remote-node-dialog")
        click("确认移除", timeout: 10)
        wait("Remove Remote Node dialog dismisses", timeout: 15) { !self.textExists("移除目标机器") }

        openNodeSwitcherPopover()
        wait("Removed node \(displayName) is gone", timeout: 15) {
            !self.buttonMatching("切换至此机器 · \(displayName)").exists
                && !self.buttonMatching("移除机器 · \(displayName)").exists
                && self.textExists("1/1 在线")
        }
        keepScreenshot("13-remote-node-removed")
        sendKey(app, .escape)
    }

    // MARK: - Helpers

    private struct ControllerStatus { let running: Bool; let exitCode: Int?; let logTail: String }
    private final class HTTPResultBox: @unchecked Sendable { var data: Data?; var statusCode = 0; var error: Error? }

    private func loadControllerBaseURL() throws -> URL {
        guard let raw = ProcessInfo.processInfo.environment["INFERYARD_REMOTE_UI_CTRL_URL"],
              let url = URL(string: raw), !raw.isEmpty
        else { throw XCTSkip("Missing INFERYARD_REMOTE_UI_CTRL_URL (run via run_remote_node.py)") }
        return url
    }

    private func performControllerRequest(method: String, path: String, payload: [String: Any]? = nil) throws -> [String: Any] {
        guard let base = ctrlBaseURL, let url = URL(string: path, relativeTo: base) else {
            throw NSError(domain: "RemoteNodeLoopbackUITests", code: 1, userInfo: [NSLocalizedDescriptionKey: "Missing controller URL"])
        }
        var req = URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 10)
        req.httpMethod = method
        if let payload {
            req.httpBody = try JSONSerialization.data(withJSONObject: payload)
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        let sem = DispatchSemaphore(value: 0), box = HTTPResultBox()
        URLSession.shared.dataTask(with: req) { data, response, err in
            box.data = data; box.statusCode = (response as? HTTPURLResponse)?.statusCode ?? 0; box.error = err; sem.signal()
        }.resume()
        _ = sem.wait(timeout: .now() + 12)
        if let err = box.error { throw err }
        guard (200..<300).contains(box.statusCode) else {
            let body = box.data.flatMap { String(data: $0, encoding: .utf8) } ?? ""
            throw NSError(domain: "RemoteNodeLoopbackUITests", code: box.statusCode, userInfo: [NSLocalizedDescriptionKey: "Controller \(method) \(path) HTTP \(box.statusCode): \(body)"])
        }
        return (box.data.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] }) ?? [:]
    }

    private func postController(_ path: String, payload: [String: Any]) throws {
        _ = try performControllerRequest(method: "POST", path: path, payload: payload)
    }

    private func controllerStatus(name: String) -> ControllerStatus {
        guard let doc = try? performControllerRequest(method: "GET", path: "/status?name=\(name)") else {
            return ControllerStatus(running: true, exitCode: nil, logTail: "<controller status unavailable>")
        }
        return ControllerStatus(running: (doc["running"] as? Bool) ?? false, exitCode: doc["exit_code"] as? Int, logTail: (doc["log_tail"] as? String) ?? "")
    }

    private func stopRemoteControllerProcesses() {
        if ctrlBaseURL != nil { _ = try? performControllerRequest(method: "POST", path: "/stop", payload: [:]) }
    }

    private func openNodeSwitcherPopover() {
        let trigger = app.popUpButtons["可用机器"].firstMatch
        expectExists(trigger, timeout: 15)
        wait("Node switcher trigger hittable", timeout: 10) {
            if !trigger.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return trigger.isHittable
        }
        if !textExists("已接入机器") { trigger.click() }
        expectText("已接入机器", timeout: 10)
        // Wait for MotionMenu entrance animation to settle so compact 28x28 action buttons are clicked at rest.
        let header = text("已接入机器")
        var lastFrame: CGRect?
        _ = poll(timeout: 2.0, pollInterval: 0.08) {
            guard header.exists else { return false }
            let cur = header.frame
            defer { lastFrame = cur }
            guard let prev = lastFrame, !cur.isEmpty else { return false }
            return abs(cur.minX - prev.minX) < 0.5 && abs(cur.minY - prev.minY) < 0.5
                && abs(cur.width - prev.width) < 0.5 && abs(cur.height - prev.height) < 0.5
        }
    }

    private func localNodeSwitchButton(excluding remoteName: String) -> XCUIElement {
        let exact = buttonMatching("切换至此机器 · 本机")
        if exact.exists { return exact }
        return app.buttons.matching(NSPredicate(
            format: "(label BEGINSWITH %@ AND label != %@) OR (title BEGINSWITH %@ AND title != %@)",
            "切换至此机器 · ", "切换至此机器 · \(remoteName)", "切换至此机器 · ", "切换至此机器 · \(remoteName)"
        )).firstMatch
    }

    private func pairingDisplayNameField() -> XCUIElement {
        let labeled = app.textFields.matching(NSPredicate(
            format: "label == %@ OR title == %@ OR placeholderValue == %@", "机器名称", "机器名称", "用于在侧边栏区分此机器"
        )).firstMatch
        return labeled.exists ? labeled : app.textFields.firstMatch
    }

    private func sidebarTunnelButton() -> XCUIElement {
        app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@ OR title BEGINSWITH %@", "本地映射端口 · ", "本地映射端口 · ")).firstMatch
    }

    private func togglePortTunnelSwitch(expectedOn: Bool) {
        let checkBox = app.checkBoxes["映射到本地端口"].firstMatch, sw = app.switches["映射到本地端口"].firstMatch
        var control = checkBox
        wait("Port Tunnel switch exists and enabled", timeout: 15) {
            if checkBox.exists && checkBox.isEnabled { control = checkBox; return true }
            if sw.exists && sw.isEnabled { control = sw; return true }
            return false
        }
        revealIfNeeded(control)
        if !control.isHittable { dismissFloatingNotificationsIfPresent() }
        wait("Port Tunnel switch hittable", timeout: 10) {
            if !control.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return control.isHittable
        }
        if String(describing: control.value ?? "") != (expectedOn ? "1" : "0") { control.click() }
    }

    private func elementText(_ element: XCUIElement) -> String {
        if !element.label.isEmpty { return element.label }
        if let val = element.value as? String, !val.isEmpty { return val }
        return element.title
    }

    private func extractSixDigitCode(from raw: String) -> String? {
        raw.range(of: #"\b(\d{3})-?(\d{3})\b"#, options: .regularExpression).map { raw[$0].filter(\.isNumber) }
    }

    private func extractHubPortFromCLI(_ raw: String) -> Int? {
        guard let range = raw.range(of: #"--hub\s+\S+:(\d{1,5})\b"#, options: .regularExpression) else { return nil }
        let token = String(raw[range])
        return token.lastIndex(of: ":").flatMap { Int(token[token.index(after: $0)...]) }
    }

    private func extractPortFromHTTPURL(_ raw: String) -> Int? {
        guard let range = raw.range(of: #"http://[^/\s]+:(\d{1,5})/"#, options: .regularExpression) else { return nil }
        let matched = String(raw[range]).dropLast()
        return matched.lastIndex(of: ":").flatMap { Int(matched[matched.index(after: $0)...]) }
    }
}
