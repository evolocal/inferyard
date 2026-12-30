import AppKit
import XCTest

@MainActor
final class FullSurfaceUITests: StudioUITestCase {
    override var failureScreenshotName: String { "Failed FullSurface Studio window" }
    override var defaultClickTimeout: TimeInterval { 20 }

    static let fakeEngineName = "llama-cpp-fake · llama-server"
    static let smallModelName = "Demo-Small-Q4_K_M.gguf"
    static let longCtxModelName = "Demo-LongCtx-Q4_K_M.gguf"
    static let dirModelName = "Demo-Dir-Model"
    static let smallModelOption = smallModelName
    static let longCtxModelOption = longCtxModelName

    func testAllPagesAndCoreInteractions() throws {
        try launchStudioApp(
            appEnvKey: "INFERYARD_FULL_UI_APP",
            homeEnvKey: "INFERYARD_FULL_UI_HOME",
            skipReason: "Set INFERYARD_FULL_UI_APP and INFERYARD_FULL_UI_HOME via run_full_surface.py",
            hostLockDirEnvKey: "INFERYARD_HOST_LOCK_DIR",
            extraEnvKeys: [
                "INFERYARD_SUPABASE_URL",
                "INFERYARD_SUPABASE_PUBLISHABLE_KEY",
                "INFERYARD_AUTH_PATH",
                "INFERYARD_APP_UPDATE_URL",
                "INFERYARD_NO_SYSTEM_PROXY",
            ]
        )

        verifyOverviewServicesAndChat()
        verifyModelsAndEngines()
        verifyBenchmarksAndReports()
        verifyOptimizeAutoTunePage()
        verifyLeaderboardSpaceFeedbackSettingsAndUpdate()
    }

    // MARK: - Shared UI Helpers

    func focusAndType(_ element: XCUIElement, _ value: String, clearFirst: Bool = false) {
        waitForHittableStable(element, description: "Input element exists and is hittable", requireEnabled: true, reveal: true, timeout: 15)
        element.click()
        if clearFirst {
            sendKey(element, "a", modifierFlags: .command)
            sendKey(element, .delete)
        }
        if !value.isEmpty {
            typeLiteralText(element, value)
        }
    }

    private func matchingInputFields(labeled label: String) -> [XCUIElement] {
        let pred = NSPredicate(format: "label == %@ OR title == %@ OR placeholderValue == %@", label, label, label)
        return [
            app.textFields.matching(pred).firstMatch,
            app.textViews.matching(pred).firstMatch,
            app.searchFields.matching(pred).firstMatch,
        ]
    }

    func waitForInputField(labeled label: String, timeout: TimeInterval = 15) -> XCUIElement {
        let candidates = matchingInputFields(labeled: label)
        var target = candidates[0]
        wait("Input field \(label) exists and is enabled", timeout: timeout) {
            for cand in candidates where cand.exists && cand.isEnabled {
                target = cand
                return true
            }
            return false
        }
        return target
    }

    func buttonStartingWith(_ prefix: String) -> XCUIElement {
        let pred = NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", prefix, prefix)
        return app.buttons.matching(pred).firstMatch
    }

    func toggleDisclosure(_ label: String, timeout: TimeInterval = 10) {
        let pred = NSPredicate(format: "label == %@ OR title == %@", label, label)
        let candidates = [
            app.disclosureTriangles.matching(pred).firstMatch,
            app.buttons.matching(pred).firstMatch,
        ]
        var target = candidates[0]
        wait("Disclosure \(label) exists and becomes hittable", timeout: timeout) {
            for cand in candidates where cand.exists && cand.isEnabled {
                self.revealIfNeeded(cand)
                if !cand.isHittable { self.dismissFloatingNotificationsIfPresent() }
                if cand.isHittable { target = cand; return true }
            }
            return false
        }
        waitForElementFrameToSettle(target)
        target.click()
    }

    func verifySidebarRunningServicePopover() {
        navigateSidebar("模型", workspace: "使用模型工作区")
        expectTab("已安装", timeout: 15)

        let engineBtn = buttonMatching("引擎 · 运行中")
        let fallbackBtn = buttonMatching("服务运行中")
        let openPopover: () -> Void = {
            var trigger = engineBtn
            self.wait("Sidebar running service status button is hittable", timeout: 10) {
                if engineBtn.exists && engineBtn.isEnabled { trigger = engineBtn }
                else if fallbackBtn.exists && fallbackBtn.isEnabled { trigger = fallbackBtn }
                else { return false }
                if !trigger.isHittable { self.dismissFloatingNotificationsIfPresent() }
                return trigger.isHittable
            }
            trigger.click()
            self.expectText("运行中的服务（1）", timeout: 10)
            self.expectExists(self.app.buttons["打开服务页"], timeout: 10)
        }

        openPopover()
        sendKey(app, .escape)
        wait("Sidebar running service popover closes on Escape", timeout: 10) {
            !self.textExists("运行中的服务（1）")
        }

        openPopover()
        click("打开服务页", timeout: 10)
        wait("Sidebar running service popover navigates to Services page", timeout: 10) {
            !self.textExists("运行中的服务（1）") && self.textExists("受管服务")
        }
    }

    func clickFirstMatching(prefix: String, timeout: TimeInterval = 15) {
        let pred = NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", prefix, prefix)
        let btn = app.buttons.matching(pred).firstMatch
        waitForHittableStable(btn, description: "Button starting with \(prefix) exists and becomes hittable", requireEnabled: true, reveal: true, timeout: timeout)
        btn.click()
    }

    func clickFirstMatchingGroup(prefix: String, timeout: TimeInterval = 15) {
        let pred = NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", prefix, prefix)
        let grp = app.groups.matching(pred).firstMatch
        waitForHittableStable(grp, description: "Group starting with \(prefix) exists and becomes hittable", requireEnabled: true, reveal: true, timeout: timeout)
        grp.click()
    }

    func clickOptionalButton(_ label: String, timeout: TimeInterval = 5) -> Bool {
        let btn = buttonMatching(label)
        guard poll(timeout: timeout, condition: {
            guard btn.exists && btn.isEnabled else { return false }
            self.revealIfNeeded(btn)
            if !btn.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return btn.isHittable
        }) else { return false }
        waitForElementFrameToSettle(btn)
        btn.click()
        return true
    }

    func toggleCheckbox(_ label: String, timeout: TimeInterval = 10) {
        let pred = NSPredicate(format: "title == %@ OR label == %@", label, label)
        let box = app.checkBoxes.matching(pred).firstMatch
        let sw = app.switches.matching(pred).firstMatch
        var target = box
        wait("Toggle \(label) exists and becomes hittable", timeout: timeout) {
            if box.exists && box.isEnabled { target = box }
            else if sw.exists && sw.isEnabled { target = sw }
            else { return false }
            self.revealIfNeeded(target)
            if !target.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return target.isHittable
        }
        waitForElementFrameToSettle(target)
        target.click()
    }

    func navigateSidebar(_ pageLabel: String, workspace: String? = nil) {
        dismissFloatingNotificationsIfPresent()
        if let workspace {
            switchWorkspace(workspace, timeout: 10)
        }
        click(pageLabel, timeout: 15)
    }

    // MARK: - Phase 1: Overview, Services & Chat

    private func verifyOverviewServicesAndChat() {
        switchWorkspace("使用模型工作区", timeout: 15)
        click("总览", timeout: 15)
        expectText("最近启动过", timeout: 20)
        expectTextContaining("Demo Preset", timeout: 15)
        keepScreenshot("0-Overview-Default")

        click("硬件详情", timeout: 10)
        wait("Overview hardware details expand", timeout: 10) {
            self.textExists("处理器") || self.anyTextContains("内存")
        }
        click("硬件详情", timeout: 10)

        click("调参启动…", timeout: 15)
        expectText("启动模型服务", timeout: 15)
        chooseMenuPrefixOption(menuLabel: "引擎", prefix: Self.fakeEngineName, timeout: 20)
        chooseMenuOption(menuLabel: "模型", exactItem: Self.smallModelOption, timeout: 20)
        RunLoop.current.run(until: Date().addingTimeInterval(0.35))
        keepScreenshot("0b-Launch-Drawer")
        toggleDisclosure("高级与额外命令行参数", timeout: 10)
        click("启动服务", timeout: 15)
        waitForManagedServiceRunning(label: "fake llama-server", timeout: 60)
        keepScreenshot("1-Services-Running")

        verifyServicesPage()
        verifyChatPage()

        navigateSidebar("服务与应用", workspace: "使用模型工作区")
        stopManagedService(label: "fake llama-server", timeout: 60)
    }

    private func verifyServicesPage() {
        navigateSidebar("服务与应用", workspace: "使用模型工作区")
        expectText("受管服务", timeout: 15)
        expectText("运行服务", timeout: 15)
        waitForElementFrameToSettle(contentScrollView, timeout: 1.5)
        RunLoop.current.run(until: Date().addingTimeInterval(0.35))
        keepScreenshot("1b-Services-Tab-Running")

        verifySidebarRunningServicePopover()
        verifyServiceConnectivity(label: "fake llama-server", screenshotName: "2-Services-Connectivity", timeout: 45)
        verifyExternalDiscoveredService()
        verifyServicesClientsTab()
    }

    private func verifyExternalDiscoveredService() {
        let externalURL = ProcessInfo.processInfo.environment["INFERYARD_FULL_UI_EXTERNAL_URL"] ?? ""
        let refreshBtn = buttonMatching("刷新服务列表")
        if poll(timeout: 3.0, condition: { refreshBtn.exists && refreshBtn.isEnabled }) {
            click("刷新服务列表", timeout: 10)
        }
        wait("External OpenAI stub appears in discovered services", timeout: 25) {
            let hasEndpoint = externalURL.isEmpty || self.anyTextContains(externalURL)
            let hasFold = self.app.disclosureTriangles["模型列表（1）"].firstMatch.exists
                || self.buttonMatching("模型列表（1）").exists
            return hasEndpoint && self.anyTextContains("外部服务") && hasFold
        }

        let foldPred = NSPredicate(format: "label == %@ OR title == %@", "模型列表（1）", "模型列表（1）")
        let folds = app.disclosureTriangles.matching(foldPred).allElementsBoundByIndex
            + app.buttons.matching(foldPred).allElementsBoundByIndex
        for fold in folds where fold.exists && fold.isEnabled {
            if anyTextContains("external-demo-model") { break }
            if isControlSelected(fold) { continue }
            revealIfNeeded(fold)
            if !fold.isHittable { dismissFloatingNotificationsIfPresent() }
            if fold.isHittable {
                waitForElementFrameToSettle(fold)
                fold.click()
                if poll(timeout: 3.0, condition: { self.anyTextContains("external-demo-model") }) {
                    break
                }
            }
        }
        expectTextContaining("external-demo-model", timeout: 10)
    }

    private func verifyServicesClientsTab() {
        let sc = contentScrollView
        if sc.exists { sc.scroll(byDeltaX: 0, deltaY: 600) }
        let clientsTab = app.tabs.matching(NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "应用接入", "应用接入")).firstMatch
        let clientsRadio = app.radioButtons.matching(NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "应用接入", "应用接入")).firstMatch
        wait("Clients tab exists on Services page", timeout: 15) { clientsTab.exists || clientsRadio.exists }
        let clientsTarget = clientsTab.exists ? clientsTab : clientsRadio
        waitForHittableStable(clientsTarget, description: "Tab 客户端 is hittable", requireEnabled: true, reveal: true, timeout: 10)
        clientsTarget.click()

        let modelMenu = app.popUpButtons["模型"].firstMatch
        wait("Clients gateway bar shows running model route and local gateway host", timeout: 15) {
            modelMenu.exists && modelMenu.isEnabled
                && self.anyTextContains("127.0.0.1:")
                && self.buttonMatching("复制网关地址").exists
                && !self.textExists("尚未启动模型")
        }
        wait("Clients tab shows installed Codex row", timeout: 15) {
            self.textExists("已安装") && self.buttonMatching("详情 · Codex").exists
        }
        waitForElementFrameToSettle(contentScrollView, timeout: 1.5)
        RunLoop.current.run(until: Date().addingTimeInterval(0.35))
        keepScreenshot("2b-Clients-Page")

        click("详情 · Codex", timeout: 15)
        expectText("客户端详情", timeout: 10)
        expectText("终端快捷启动", timeout: 10)
        waitForElementFrameToSettle(contentScrollView, timeout: 1.5)
        keepScreenshot("2c-Clients-Detail")

        toggleDisclosure("高级", timeout: 10)
        expectText("本地网关地址", timeout: 10)
        expectText("配置文件", timeout: 10)
        expectText("配置片段", timeout: 10)
        RunLoop.current.run(until: Date().addingTimeInterval(0.45))
        keepScreenshot("2d-Clients-Detail-Advanced")

        let copyGWInDrawer = (app.dialogs.allElementsBoundByIndex.last(where: { $0.exists && !$0.frame.isEmpty }) ?? app!)
            .buttons.matching(NSPredicate(format: "title == %@ OR label == %@", "复制网关地址", "复制网关地址")).firstMatch
        waitForHittableStable(copyGWInDrawer, description: "Copy gateway URL button inside Codex detail drawer is hittable", requireEnabled: true, reveal: true, timeout: 10)
        copyGWInDrawer.click()
        expectText("已复制本地网关地址", timeout: 10)
        dismissFloatingNotificationsIfPresent()

        verifyCodexConfigureAndRestoreInIsolatedHome()

        if buttonMatching("完成").exists || buttonMatching("关闭").exists {
            let closeLabel = buttonMatching("完成").exists ? "完成" : "关闭"
            closeDrawer(closeLabel: closeLabel, markerText: "客户端详情")
        }

        selectTab("模型服务", timeout: 15)
        expectText("受管服务", timeout: 15)
    }

    private func verifyCodexConfigureAndRestoreInIsolatedHome() {
        let codexConfigPath = ProcessInfo.processInfo.environment["INFERYARD_FULL_UI_HOME"]
            .map { URL(fileURLWithPath: $0).appendingPathComponent(".codex/config.toml").path }
        let activeScope: () -> XCUIElement = {
            self.app.dialogs.allElementsBoundByIndex.last(where: { $0.exists && !$0.frame.isEmpty }) ?? self.app!
        }
        let drawerButton: (String) -> XCUIElement = { label in
            activeScope().buttons.matching(NSPredicate(format: "title == %@ OR label == %@", label, label)).firstMatch
        }

        let writeCfgBtn = drawerButton("仅写入配置")
        waitForHittableStable(writeCfgBtn, description: "Codex configure-only button is hittable", requireEnabled: true, reveal: true, timeout: 15)
        writeCfgBtn.click()
        wait("Codex config write succeeds and exposes Restore and Update actions", timeout: 20) {
            let restoreBtn = drawerButton("断开并恢复")
            let updateBtn = drawerButton("更新配置")
            return restoreBtn.exists && restoreBtn.isEnabled && updateBtn.exists
        }
        if let codexConfigPath {
            let written = (try? String(contentsOfFile: codexConfigPath, encoding: .utf8)) ?? ""
            XCTAssertTrue(
                written.contains("[model_providers.inferyard]") && written.contains("127.0.0.1:"),
                "Expected isolated Codex config.toml to include InferYard provider, got:\n\(written)"
            )
        }
        dismissFloatingNotificationsIfPresent()

        let restoreBtn = drawerButton("断开并恢复")
        waitForHittableStable(restoreBtn, description: "Codex restore button is hittable", requireEnabled: true, reveal: true, timeout: 15)
        restoreBtn.click()
        wait("Codex restore removes InferYard config and returns to Configure Only", timeout: 20) {
            !drawerButton("断开并恢复").exists && drawerButton("仅写入配置").exists
        }
        if let codexConfigPath {
            let restored = (try? String(contentsOfFile: codexConfigPath, encoding: .utf8)) ?? ""
            XCTAssertFalse(
                restored.contains("[model_providers.inferyard]"),
                "Expected isolated Codex config.toml to remove InferYard provider after restore, got:\n\(restored)"
            )
        }
        dismissFloatingNotificationsIfPresent()
    }

    private func verifyChatPage() {
        let chatNav = buttonMatching("对话")
        wait("Chat nav item appears once a service is running", timeout: 20) { chatNav.exists && chatNav.isEnabled }
        click("对话", timeout: 15)
        keepScreenshot("3a-Chat-Empty")

        clickSectionSwitch("润色邮件与沟通文案", timeout: 15)
        wait("Chat receives streamed assistant reply and collapsed thinking header", timeout: 45) {
            self.anyTextContains("本地模拟引擎回复") && self.descendantStartingWith("已折叠思考").exists
        }
        XCTAssertFalse(
            self.anyTextContains("先确认问题要点"),
            "Thinking body must remain collapsed by default when thinking mode is off"
        )
        keepScreenshot("3-Chat-CollapsedThinking")
        clickFirstMatching(prefix: "已折叠思考", timeout: 10)
        expectTextContaining("先确认问题要点", timeout: 10)
        wait("Expanded thinking header switches back to 思考过程", timeout: 10) {
            self.descendantStartingWith("思考过程").exists
        }
        keepScreenshot("3-Chat-Streamed")
        clickFirstMatching(prefix: "思考过程", timeout: 10)
        wait("Thinking body collapses after second click", timeout: 10) {
            !self.anyTextContains("先确认问题要点") && self.descendantStartingWith("已折叠思考").exists
        }

        click("对话参数", timeout: 15)
        expectText("常用采样档位", timeout: 10)
        let tempField = waitForInputField(labeled: "温度", timeout: 10)
        let preciseSeg = selectSegment("精确 0.2", reveal: true, timeout: 10)
        XCTAssertTrue(isControlSelected(preciseSeg), "Precise 0.2 preset must become selected")
        wait("Precise 0.2 updates temperature input to 0.2", timeout: 10) {
            (tempField.value as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) == "0.2"
        }
        click("恢复默认", timeout: 10)
        let balancedSeg = waitForSegmentControl("均衡 0.7", timeout: 10)
        wait("Reset defaults restores Balanced 0.7 preset and temperature 0.7", timeout: 10) {
            self.isControlSelected(balancedSeg)
                && !self.isControlSelected(preciseSeg)
                && (tempField.value as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) == "0.7"
        }
        closeDrawer(closeLabel: "完成", markerText: "常用采样档位")

        click("历史会话", timeout: 15)
        let seededChatBtn = buttonStartingWith("Seeded UI Chat")
        wait("Seeded chat history row appears", timeout: 15) { seededChatBtn.exists }
        let histSearch = waitForInputField(labeled: "搜索历史会话…", timeout: 10)
        focusAndType(histSearch, "NoSuchSessionXYZ", clearFirst: true)
        wait("Non-matching history search hides seeded session and shows empty state", timeout: 10) {
            !seededChatBtn.exists && self.textExists("没有匹配的会话记录")
        }
        focusAndType(histSearch, "Seeded", clearFirst: true)
        wait("Filtered seeded chat history row returns", timeout: 10) { seededChatBtn.exists }
        focusAndType(histSearch, "", clearFirst: true)
        clickFirstMatching(prefix: "Seeded UI Chat", timeout: 10)
        expectTextContaining("InferYard Studio 提供本地模型服务管理", timeout: 15)

        click("清空对话", timeout: 15)
        wait("Clear chat returns to empty starter state", timeout: 10) {
            self.buttonMatching("润色邮件与沟通文案").exists && !self.anyTextContains("InferYard Studio 提供本地模型服务管理")
        }

        let composer = waitForInputField(labeled: "输入消息开始对话…", timeout: 10)
        focusAndType(composer, "手动输入测试消息", clearFirst: true)
        click("发送", timeout: 15)
        wait("Manual chat message sends and receives streamed reply", timeout: 45) {
            self.anyTextContains("手动输入测试消息") && self.anyTextContains("本地模拟引擎回复")
        }

        click("历史会话", timeout: 15)
        click("新对话", timeout: 15)
        wait("New chat starts a clean blank session", timeout: 10) {
            self.buttonMatching("润色邮件与沟通文案").exists && !self.anyTextContains("手动输入测试消息")
        }
    }

    // MARK: - Phase 2: Models & Engines

    private func verifyModelsAndEngines() {
        verifyModelsPage()
        verifyEnginesPage()
    }

    private func verifyModelsPage() {
        navigateSidebar("模型", workspace: "使用模型工作区")
        selectTab("推荐", timeout: 15)
        wait("Recommended tab renders real hardware recommendations", timeout: 15) {
            (self.textExists("为当前机器推荐") || self.textExists("其他可选模型") || self.anyTextContains("个版本"))
                && !self.textExists("暂无硬件推荐")
        }

        selectTab("已安装", timeout: 15)
        expectInstalledModelCard(title: Self.smallModelName, format: "GGUF", timeout: 20)
        expectInstalledModelCard(title: Self.longCtxModelName, format: "GGUF", timeout: 20)
        expectInstalledModelCard(title: Self.dirModelName, format: "目录模型", timeout: 20)
        keepScreenshot("4a-Models-Installed")

        let searchField = waitForInputField(labeled: "搜索已安装模型、架构或量化…", timeout: 10)
        focusAndType(searchField, "Demo-Small", clearFirst: true)
        wait("Installed search filters out Demo-LongCtx while keeping Demo-Small", timeout: 10) {
            self.textExists(Self.smallModelName) && !self.textExists(Self.longCtxModelName)
        }
        focusAndType(searchField, "", clearFirst: true)
        expectInstalledModelCard(title: Self.longCtxModelName, format: "GGUF", timeout: 15)

        click("比较引擎 · \(Self.dirModelName)", timeout: 15)
        expectText("比较引擎", timeout: 10)
        wait("Compare Engines dialog lists multiple compatible engine families", timeout: 10) {
            self.anyTextContains("mlx-lm") && self.anyTextContains("vLLM")
        }
        click("关闭", timeout: 10)
        wait("Compare Engines dialog closes cleanly", timeout: 10) {
            !self.app.dialogs["比较引擎"].firstMatch.exists && !self.textExists("比较引擎")
        }

        click("更多 · \(Self.smallModelName)", timeout: 15)
        clickPopoverMenuItem("删除 · \(Self.smallModelName)", timeout: 10)
        expectExists(buttonMatching("确认删除"), timeout: 10)
        click("取消", timeout: 10)
        wait("Delete confirm dialog closes safely", timeout: 10) { !self.buttonMatching("确认删除").exists }

        verifyModelsURLEvalDrawer()

        selectTab("可下载", timeout: 15)
        expectText("可下载模型", timeout: 15)
        expectText("下载源", timeout: 10)
        toggleDisclosure("自定义模型地址", timeout: 15)
        keepScreenshot("4-Models-Downloadable")
    }

    private func verifyModelsURLEvalDrawer() {
        click("一键运行", timeout: 15)
        expectText("安全预检、匹配量化与引擎，下载后直接启动服务", timeout: 10)
        let drawerScope = { self.app.dialogs.allElementsBoundByIndex.last(where: { $0.exists && !$0.frame.isEmpty }) ?? self.app! }
        let preflightBtn = drawerScope().buttons.matching(NSPredicate(format: "title == %@ OR label == %@", "安全预检", "安全预检")).firstMatch
        expectExists(preflightBtn, timeout: 10)
        XCTAssertFalse(preflightBtn.isEnabled, "URL Eval preflight must start disabled when URL is empty")

        let urlField = waitForInputField(labeled: "模型地址", timeout: 10)
        focusAndType(urlField, "http://insecure.example/model.gguf", clearFirst: true)
        expectText("请输入完整的 HTTPS URL。", timeout: 10)
        XCTAssertFalse(preflightBtn.isEnabled, "URL Eval preflight must remain disabled for non-HTTPS URL")

        _ = selectSegment("一键测评", reveal: true, timeout: 10)
        let oneClickEvalBtn = drawerScope().buttons.matching(NSPredicate(format: "title == %@ OR label == %@", "一键下载并测评", "一键下载并测评")).firstMatch
        expectExists(oneClickEvalBtn, timeout: 10)
        XCTAssertFalse(oneClickEvalBtn.isEnabled, "One-click eval submit must stay disabled before preflight")

        focusAndType(urlField, "", clearFirst: true)
        let cancelBtn = drawerScope().buttons.matching(NSPredicate(format: "title == %@ OR label == %@", "取消", "取消")).firstMatch
        waitForHittableStable(cancelBtn, description: "URL Eval drawer cancel button is hittable", requireEnabled: true, reveal: true, timeout: 10)
        cancelBtn.click()
        wait("URL Eval drawer closes cleanly", timeout: 10) {
            !self.textExists("安全预检、匹配量化与引擎，下载后直接启动服务") && !self.buttonMatching("一键下载并测评").exists
        }
    }

    private func verifyEnginesPage() {
        navigateSidebar("引擎", workspace: "使用模型工作区")
        expectText("已安装的引擎", timeout: 15)
        wait("Staged fake llama.cpp engine is verified", timeout: 30) {
            self.textExists("已核验") && self.anyTextContains(Self.fakeEngineName)
        }

        click("注册本地引擎", timeout: 15)
        expectText("引擎类型", timeout: 10)
        click("收起注册表单", timeout: 10)
        wait("Register local engine form collapses", timeout: 10) { !self.textExists("引擎类型") }

        expectText("可下载引擎", timeout: 15)
        clickFirstMatchingGroup(prefix: "版本与地址 · ", timeout: 15)
        expectText("引擎详情", timeout: 10)
        if app.checkBoxes["仅正式版"].firstMatch.exists || app.switches["仅正式版"].firstMatch.exists {
            toggleCheckbox("仅正式版", timeout: 5)
            toggleCheckbox("仅正式版", timeout: 5)
        }
        sendKey(app, .escape)
        wait("Engine install drawer closes on Escape", timeout: 10) {
            !self.textExists("引擎详情") && !self.app.checkBoxes["仅正式版"].firstMatch.exists
        }
        waitForElementFrameToSettle(contentScrollView, timeout: 1.5)
        RunLoop.current.run(until: Date().addingTimeInterval(0.35))
        keepScreenshot("5-Engines-Verified")
    }
}
