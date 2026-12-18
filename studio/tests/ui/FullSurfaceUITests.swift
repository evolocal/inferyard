import AppKit
import XCTest

@MainActor
final class FullSurfaceUITests: StudioUITestCase {
    override var failureScreenshotName: String { "Failed FullSurface Studio window" }
    override var defaultClickTimeout: TimeInterval { 20 }

    static let fakeEngineName = "llama-cpp-fake · llama-server"
    static let smallModelName = "Demo-Small-Q4_K_M.gguf"
    static let longCtxModelName = "Demo-LongCtx-Q4_K_M.gguf"
    static let smallModelOption = "\(smallModelName) · GGUF"
    static let longCtxModelOption = "\(longCtxModelName) · GGUF"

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
        verifyLeaderboardSpaceFeedbackSettingsAndUpdate()
    }

    // MARK: - Shared UI Helpers

    func activeScrollContainer() -> XCUIElement {
        let openDialogs = app.dialogs.allElementsBoundByIndex.filter { $0.exists && !$0.frame.isEmpty }
        if let dialog = openDialogs.last {
            let tallScrolls = dialog.descendants(matching: .scrollView).allElementsBoundByIndex.filter {
                $0.exists && $0.frame.height > 100
            }
            if let mainScroll = tallScrolls.max(by: { $0.frame.height < $1.frame.height }) {
                return mainScroll
            }
        }
        return contentScrollView
    }

    override func revealIfNeeded(_ element: XCUIElement) {
        let scroll = activeScrollContainer()
        guard scroll.exists else { return }
        let initialViewport = scroll.frame, initialFrame = element.frame
        if initialFrame.isEmpty || initialViewport.isEmpty
            || initialFrame.maxX <= initialViewport.minX || initialFrame.minX >= initialViewport.maxX {
            return
        }
        if element.isHittable && (initialFrame.minY >= initialViewport.maxY || initialFrame.maxY <= initialViewport.minY) {
            return
        }
        for _ in 0..<8 {
            let viewport = scroll.frame, frame = element.frame
            if frame.isEmpty || viewport.isEmpty || frame.maxX <= viewport.minX || frame.minX >= viewport.maxX { return }
            if frame.minY >= viewport.minY && frame.maxY <= viewport.maxY { return }
            let margin = min(24.0, max(0.0, (viewport.height - frame.height) / 2))
            let delta = frame.maxY > viewport.maxY
                ? (viewport.maxY - frame.maxY - margin)
                : (viewport.minY - frame.minY + margin)
            scroll.scroll(byDeltaX: 0, deltaY: delta.rounded(.awayFromZero))
            RunLoop.current.run(until: Date().addingTimeInterval(0.08))
            if abs(element.frame.minY - frame.minY) < 0.5 { return }
        }
    }

    override func selectTab(_ name: String, timeout: TimeInterval = 5) {
        let tab = waitForTab(name, timeout: timeout)
        wait("Tab \(name) is hittable", timeout: timeout) {
            guard tab.exists else { return false }
            if !tab.isHittable { self.revealBeforeClick(tab) }
            if !tab.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return tab.isHittable
        }
        tab.click()
    }

    @discardableResult
    override func selectSegment(_ name: String, in scope: XCUIElement? = nil, reveal: Bool = false, timeout: TimeInterval = 5) -> XCUIElement {
        let root = scope ?? app!
        let pred = NSPredicate(format: "title == %@ OR label == %@", name, name)
        let candidates = [root.radioButtons.matching(pred).firstMatch, root.tabs.matching(pred).firstMatch, root.buttons.matching(pred).firstMatch]
        var found = candidates[0]
        wait("Missing segment: \(name)", timeout: timeout) {
            for candidate in candidates where candidate.exists { found = candidate; return true }
            return false
        }
        wait("Segment \(name) is hittable", timeout: timeout) {
            guard found.exists else { return false }
            if reveal && !found.isHittable { self.revealBeforeClick(found) }
            if !found.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return found.isHittable
        }
        found.click()
        return found
    }

    func clickPopoverMenuItem(_ title: String, timeout: TimeInterval = 10) {
        let pred = NSPredicate(format: "title == %@ OR label == %@", title, title)
        let winMenu = mainWindow.menuItems.matching(pred).firstMatch
        let appMenu = app.menuItems.matching(pred).firstMatch
        let buttonItem = buttonMatching(title)
        var chosenMenu: XCUIElement?
        wait("Menu item \(title) has non-empty frame", timeout: timeout) {
            if winMenu.exists && winMenu.isEnabled && winMenu.frame.width > 1 && winMenu.frame.height > 1 {
                chosenMenu = winMenu
                return true
            }
            if appMenu.exists && appMenu.isEnabled && appMenu.frame.width > 1 && appMenu.frame.height > 1 {
                chosenMenu = appMenu
                return true
            }
            return buttonItem.exists && buttonItem.isEnabled && buttonItem.isHittable
        }
        if let item = chosenMenu {
            item.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).click()
        } else {
            buttonItem.click()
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
            return buttonItem.exists && buttonItem.isEnabled && buttonItem.isHittable
        }) else { return false }
        if let item = chosenMenu {
            item.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).click()
        } else {
            buttonItem.click()
        }
        return true
    }

    func focusAndType(_ element: XCUIElement, _ value: String, clearFirst: Bool = false) {
        wait("Input element exists and is hittable", timeout: 15) {
            guard element.exists && element.isEnabled else { return false }
            self.revealIfNeeded(element)
            if !element.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return element.isHittable
        }
        element.click()
        if clearFirst {
            element.typeKey("a", modifierFlags: .command)
            element.typeKey(.delete, modifierFlags: [])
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

    func optionalInputField(labeled label: String, timeout: TimeInterval = 5) -> XCUIElement? {
        let candidates = matchingInputFields(labeled: label)
        var target: XCUIElement?
        _ = poll(timeout: timeout) {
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
        target.click()
    }

    func verifyManagedServiceConnectivity(label: String, screenshotName: String? = nil, timeout: TimeInterval = 45) {
        let moreBtn = app.buttons.matching(
            NSPredicate(format: "title == %@ OR label == %@ OR title BEGINSWITH %@ OR label BEGINSWITH %@",
                        "更多", "更多", "更多 · ", "更多 · ")
        ).firstMatch
        wait("Managed service overflow button exists and becomes hittable", timeout: 15) {
            guard moreBtn.exists && moreBtn.isEnabled else { return false }
            self.revealIfNeeded(moreBtn)
            if !moreBtn.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return moreBtn.isHittable
        }
        moreBtn.click()
        clickPopoverMenuItem("调用示例", timeout: 10)
        expectText("连通性测试", timeout: 10)
        click("发一条测试请求", timeout: 15)
        let okLine = descendantStartingWith("HTTP 200 · 延迟 "), replyLine = descendantStartingWith("回复：")
        wait("Connectivity test on \(label) returns HTTP 200 and non-empty reply", timeout: timeout) {
            if self.anyTextContains("请求失败：") {
                XCTFail("Connectivity test failed on running \(label) service")
                return true
            }
            guard okLine.exists && replyLine.exists else { return false }
            let raw = replyLine.label.isEmpty ? replyLine.title : replyLine.label
            return !raw.replacingOccurrences(of: "回复：", with: "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
        if let screenshotName { keepScreenshot(screenshotName) }
        closeDrawer(closeLabel: "关闭调用示例", markerText: "连通性测试")
    }

    func clickFirstMatching(prefix: String, timeout: TimeInterval = 15) {
        let pred = NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", prefix, prefix)
        let btn = app.buttons.matching(pred).firstMatch
        wait("Button starting with \(prefix) exists and becomes hittable", timeout: timeout) {
            guard btn.exists && btn.isEnabled else { return false }
            self.revealIfNeeded(btn)
            if !btn.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return btn.isHittable
        }
        btn.click()
    }

    func clickFirstMatchingGroup(prefix: String, timeout: TimeInterval = 15) {
        let pred = NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", prefix, prefix)
        let grp = app.groups.matching(pred).firstMatch
        wait("Group starting with \(prefix) exists and becomes hittable", timeout: timeout) {
            guard grp.exists && grp.isEnabled else { return false }
            self.revealIfNeeded(grp)
            if !grp.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return grp.isHittable
        }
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
        switchWorkspace("推理工作区", timeout: 15)
        click("总览", timeout: 15)
        expectText("最近启动过", timeout: 20)
        expectTextContaining("Demo Preset", timeout: 15)

        if clickOptionalButton("硬件详情", timeout: 5) {
            _ = poll(timeout: 2.0) { self.anyTextContains("Apple") || self.anyTextContains("内存") }
            _ = clickOptionalButton("硬件详情", timeout: 5)
        }

        click("启动模型", timeout: 15)
        expectText("启动模型服务", timeout: 15)
        chooseMenuPrefixOption(menuLabel: "引擎", prefix: Self.fakeEngineName, timeout: 20)
        chooseMenuOption(menuLabel: "模型", exactItem: Self.smallModelOption, timeout: 20)
        toggleDisclosure("高级与额外命令行参数", timeout: 10)
        click("启动服务", timeout: 15)
        waitForManagedServiceRunning(label: "fake llama-server", timeout: 60)
        keepScreenshot("1-Services-Running")

        verifyServicesPage()
        verifyChatPage()

        navigateSidebar("服务", workspace: "推理工作区")
        stopManagedService(label: "fake llama-server", timeout: 60)
    }

    private func verifyServicesPage() {
        navigateSidebar("服务", workspace: "推理工作区")
        expectText("受管服务", timeout: 15)
        expectText("运行服务", timeout: 15)

        verifyManagedServiceConnectivity(label: "fake llama-server", screenshotName: "2-Services-Connectivity", timeout: 45)

        _ = clickOptionalButton("刷新服务列表", timeout: 5)
        wait("External discovered service appears on Services page", timeout: 25) {
            self.anyTextContains("外部服务")
                || self.buttonMatching("去测评").exists
                || self.anyTextContains("external-demo-model")
        }

        if clickOptionalButton("接入 Magpie", timeout: 8) {
            expectText("接入 Magpie", timeout: 10)
            if !clickOptionalButton("关闭", timeout: 5) {
                app.typeKey(.escape, modifierFlags: [])
            }
        }
    }

    private func verifyChatPage() {
        let chatNav = buttonMatching("对话")
        wait("Chat nav item appears once a service is running", timeout: 20) { chatNav.exists && chatNav.isEnabled }
        click("对话", timeout: 15)

        clickSectionSwitch("技术速答", timeout: 15)
        wait("Chat receives streamed assistant reply and thinking header", timeout: 45) {
            self.anyTextContains("本地模拟引擎回复") && self.descendantStartingWith("思考过程").exists
        }
        clickFirstMatching(prefix: "思考过程", timeout: 10)
        _ = poll(timeout: 2.0) { self.anyTextContains("先确认问题要点") }
        clickFirstMatching(prefix: "思考过程", timeout: 10)
        keepScreenshot("3-Chat-Streamed")

        click("对话参数", timeout: 15)
        expectText("常用采样档位", timeout: 10)
        _ = selectSegment("精确 0.2", reveal: true, timeout: 10)
        click("恢复默认", timeout: 10)
        closeDrawer(closeLabel: "完成", markerText: "常用采样档位")

        click("历史会话", timeout: 15)
        let seededChatBtn = buttonStartingWith("Seeded UI Chat")
        wait("Seeded chat history row appears", timeout: 15) { seededChatBtn.exists }
        if let histSearch = optionalInputField(labeled: "搜索历史会话…", timeout: 5) {
            focusAndType(histSearch, "Seeded", clearFirst: true)
            wait("Filtered seeded chat history row stays visible", timeout: 10) { seededChatBtn.exists }
        }
        clickFirstMatching(prefix: "Seeded UI Chat", timeout: 10)
        expectTextContaining("InferYard Studio 提供本地模型服务管理", timeout: 15)

        click("清空对话", timeout: 15)
        expectExists(buttonMatching("技术速答"), timeout: 10)
        click("历史会话", timeout: 15)
        click("新对话", timeout: 15)
    }

    // MARK: - Phase 2: Models & Engines

    private func verifyModelsAndEngines() {
        verifyModelsPage()
        verifyEnginesPage()
    }

    private func verifyModelsPage() {
        navigateSidebar("模型", workspace: "推理工作区")
        selectTab("推荐", timeout: 15)
        selectTab("已安装", timeout: 15)
        expectInstalledModelCard(title: Self.smallModelName, format: "GGUF", timeout: 20)

        if let searchField = optionalInputField(labeled: "搜索已安装模型、架构或量化…", timeout: 5) {
            focusAndType(searchField, "Demo-Small", clearFirst: true)
            expectInstalledModelCard(title: Self.smallModelName, format: "GGUF", timeout: 10)
            focusAndType(searchField, "", clearFirst: true)
        }

        let compareBtn = buttonMatching("比较引擎 · \(Self.smallModelName)")
        if poll(timeout: 8.0, condition: { compareBtn.exists }) {
            click("比较引擎 · \(Self.smallModelName)", timeout: 10)
            expectText("比较引擎", timeout: 10)
            closeDrawer(closeLabel: "关闭", markerText: "比较引擎")
        }

        let moreLabel = "更多 · \(Self.smallModelName)"
        if clickOptionalButton(moreLabel, timeout: 10) {
            let delLabel = "删除 · \(Self.smallModelName)"
            if clickOptionalPopoverMenuItem(delLabel, timeout: 5.0) {
                expectExists(buttonMatching("确认删除"), timeout: 10)
                click("取消", timeout: 10)
                wait("Delete confirm dialog closes safely", timeout: 10) { !self.buttonMatching("确认删除").exists }
            } else {
                app.typeKey(.escape, modifierFlags: [])
            }
        }

        selectTab("可下载", timeout: 15)
        toggleDisclosure("自定义模型地址", timeout: 15)
        keepScreenshot("4-Models-Downloadable")
    }

    private func verifyEnginesPage() {
        navigateSidebar("引擎", workspace: "推理工作区")
        expectText("已安装的引擎", timeout: 15)
        wait("Staged fake llama.cpp engine is verified", timeout: 30) {
            self.textExists("已核验") && self.anyTextContains(Self.fakeEngineName)
        }

        click("注册本地引擎", timeout: 15)
        expectText("引擎类型", timeout: 10)
        if !clickOptionalButton("收起注册表单", timeout: 5) {
            _ = clickOptionalButton("收起", timeout: 5)
        }

        expectText("可下载引擎", timeout: 15)
        clickFirstMatchingGroup(prefix: "版本与地址 · ", timeout: 15)
        wait("Engine install drawer opens", timeout: 10) {
            self.textExists("引擎详情") || self.anyTextContains("仅正式版")
        }
        if app.checkBoxes["仅正式版"].firstMatch.exists || app.switches["仅正式版"].firstMatch.exists {
            toggleCheckbox("仅正式版", timeout: 5)
            toggleCheckbox("仅正式版", timeout: 5)
        }
        app.typeKey(.escape, modifierFlags: [])
        keepScreenshot("5-Engines-Verified")
    }
}
