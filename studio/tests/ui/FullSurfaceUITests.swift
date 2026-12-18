import AppKit
import XCTest

@MainActor
final class FullSurfaceUITests: StudioUITestCase {
    override var failureScreenshotName: String { "Failed FullSurface Studio window" }
    override var defaultClickTimeout: TimeInterval { 20 }

    static let fakeEngineName = "llama-cpp-fake · llama-server"
    static let smallModelName = "Demo-Small-Q4_K_M.gguf"
    static let longCtxModelName = "Demo-LongCtx-Q4_K_M.gguf"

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
        typeLiteralText(element, value)
    }

    func inputField(labeled label: String) -> XCUIElement {
        let pred = NSPredicate(format: "label == %@ OR title == %@ OR placeholderValue == %@", label, label, label)
        let tf = app.textFields.matching(pred).firstMatch
        if tf.exists { return tf }
        let tv = app.textViews.matching(pred).firstMatch
        if tv.exists { return tv }
        let sf = app.searchFields.matching(pred).firstMatch
        if sf.exists { return sf }
        return app.descendants(matching: .any).matching(pred).firstMatch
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
        expectText("Demo Preset", timeout: 15)

        if clickOptionalButton("硬件详情", timeout: 5) {
            _ = poll(timeout: 2.0) { self.anyTextContains("Apple") || self.anyTextContains("内存") }
            _ = clickOptionalButton("硬件详情", timeout: 5)
        }

        click("启动模型", timeout: 15)
        expectText("启动模型服务", timeout: 15)
        chooseMenuPrefixOption(menuLabel: "引擎", prefix: Self.fakeEngineName, timeout: 20)
        chooseMenuOption(menuLabel: "模型", exactItem: Self.smallModelName, timeout: 20)
        clickSectionSwitch("高级与额外命令行参数", timeout: 10)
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

        verifyServiceConnectivity(label: "fake llama-server", screenshotName: "2-Services-Connectivity", timeout: 45)

        _ = clickOptionalButton("刷新服务列表", timeout: 5)
        wait("External discovered service appears on Services page", timeout: 25) {
            self.textExists("本机发现的其他服务") || self.anyTextContains("external-demo-model")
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
        expectText("Seeded UI Chat", timeout: 15)
        let histSearch = inputField(labeled: "搜索历史会话…")
        if histSearch.exists {
            focusAndType(histSearch, "Seeded", clearFirst: true)
            expectText("Seeded UI Chat", timeout: 10)
        }
        clickSectionSwitch("Seeded UI Chat", timeout: 10)
        expectTextContaining("InferYard Studio 提供本地模型服务管理", timeout: 15)

        click("历史会话", timeout: 15)
        click("新对话", timeout: 15)
        click("清空对话", timeout: 15)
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

        let searchField = inputField(labeled: "搜索已安装模型、架构或量化…")
        if searchField.exists {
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
            let delItem = app.menuItems[delLabel].firstMatch.exists
                ? app.menuItems[delLabel].firstMatch
                : buttonMatching(delLabel)
            if poll(timeout: 5.0, condition: { delItem.exists && delItem.isHittable }) {
                delItem.click()
                expectText("确认删除", timeout: 10)
                click("取消", timeout: 10)
                wait("Delete confirm dialog closes safely", timeout: 10) { !self.textExists("确认删除") }
            } else {
                app.typeKey(.escape, modifierFlags: [])
            }
        }

        selectTab("可下载", timeout: 15)
        clickSectionSwitch("自定义模型地址", timeout: 15)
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
        clickFirstMatching(prefix: "版本与地址 · ", timeout: 15)
        wait("Engine install drawer opens", timeout: 10) {
            self.textExists("仅正式版") || self.textExists("引擎详情")
        }
        if app.checkBoxes["仅正式版"].firstMatch.exists || app.switches["仅正式版"].firstMatch.exists {
            toggleCheckbox("仅正式版", timeout: 5)
            toggleCheckbox("仅正式版", timeout: 5)
        }
        app.typeKey(.escape, modifierFlags: [])
        keepScreenshot("5-Engines-Verified")
    }
}
