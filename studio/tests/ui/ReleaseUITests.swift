import XCTest

@MainActor
final class ReleaseUITests: StudioUITestCase {
    override var screenshotWindow: XCUIElement { app.windows["InferYard Studio"] }
    override var failureScreenshotName: String { "Failed production window" }
    override var defaultClickTimeout: TimeInterval { 10 }

    override func setUpWithError() throws {
        try launchStudioApp(
            appEnvKey: "INFERYARD_RELEASE_APP",
            homeEnvKey: "INFERYARD_RELEASE_HOME",
            skipReason: "Production package smoke requires run_release.py",
            activate: false,
            windowTimeout: 15,
            exactWindowTitle: "InferYard Studio"
        )
    }

    func testProductionPagesAndRealReport() {
        switchWorkspace("模型测评工作区", timeout: 10)
        click("测评报告")
        expectTab("测评报告", timeout: 10)
        openRealReport(verifyShareCardModal: true)

        switchWorkspace("使用模型工作区", timeout: 10)
        click("模型")
        expectTab("推荐", timeout: 10)
        selectTab("已安装", timeout: 10)
        expectText("已安装的模型")
        selectTab("可下载", timeout: 10)
        expectText("可下载模型")
        expectExists(app.buttons["重新扫描"], timeout: 10)
        openAndCloseHardwareStatus()
        openAndCloseEngineStatus()
        click("引擎")
        expectExists(app.buttons["检查引擎更新"], timeout: 10)
        click("服务与应用")
        expectText("受管服务")
        openAndEscapePairingDialog()
        verifySidebarShortcutAndResponsiveResize()

        click("设置")
        for tab in ["通用", "下载与网络", "桌面与后台", "工作区", "关于"] {
            expectTab(tab, timeout: 10)
        }
        keepScreenshot("Production settings")
        selectTab("工作区", timeout: 10)
        expectText("工作区目录")
        guard let workspace = ProcessInfo.processInfo.environment["INFERYARD_RELEASE_WORKSPACE"], !workspace.isEmpty else {
            XCTFail("Missing INFERYARD_RELEASE_WORKSPACE")
            return
        }
        expectText(workspace)
        verifyAppearanceLiveLanguageAndAbout()

        switchWorkspace("模型测评工作区", timeout: 10)
        click("测评报告")
        openRealReport(verifyShareCardModal: false)
    }

    private func verifySidebarShortcutAndResponsiveResize() {
        app.activate()
        waitForElementFrameToSettle(screenshotWindow)
        let originalWidth = max(screenshotWindow.frame.width, 1120)
        let toggleBtn = app.buttons["展开或收起侧边栏"].firstMatch
        let settingsBtn = buttonMatching("设置")
        let overviewBtn = buttonMatching("总览")
        let sidebarNav = app.descendants(matching: .any).matching(
            NSPredicate(format: "label == %@ OR title == %@", "侧边栏导航", "侧边栏导航")
        ).firstMatch

        defer {
            if screenshotWindow.exists && screenshotWindow.frame.width < 1000 {
                _ = resizeMainWindow(toWidth: originalWidth, tolerance: 40)
                _ = poll(timeout: 5) { sidebarNav.exists && settingsBtn.exists }
            }
        }

        // 1. Native Cmd+\ collapses and expands desktop sidebar.
        expectExists(toggleBtn, timeout: 10)
        expectExists(settingsBtn, timeout: 10)
        waitForElementFrameToSettle(toggleBtn)
        let expandedMinX = toggleBtn.frame.minX
        XCTAssertGreaterThan(
            expandedMinX,
            screenshotWindow.frame.minX + 100,
            "Expanded sidebar toggle button should sit near the sidebar trailing edge"
        )

        sendKey(screenshotWindow, "\\", modifierFlags: .command)
        wait("Cmd+\\ collapses desktop sidebar", timeout: 5) {
            !sidebarNav.exists && !settingsBtn.exists && toggleBtn.exists && toggleBtn.frame.minX < expandedMinX - 50
        }
        waitForElementFrameToSettle(toggleBtn)

        sendKey(screenshotWindow, "\\", modifierFlags: .command)
        wait("Cmd+\\ restores desktop sidebar", timeout: 5) {
            sidebarNav.exists && settingsBtn.exists && toggleBtn.exists && toggleBtn.frame.minX >= expandedMinX - 5
        }
        waitForElementFrameToSettle(toggleBtn)

        // 2. Native window resize <768px enters mobile breakpoint with overlay drawer and restores cleanly.
        let narrowWidth = resizeMainWindow(toWidth: 680, tolerance: 40)
        XCTAssertLessThan(narrowWidth, 768, "Window should resize below 768px mobile breakpoint (got \(narrowWidth))")
        wait("Desktop sidebar hides below 768px mobile breakpoint", timeout: 5) {
            !sidebarNav.exists && !settingsBtn.exists && !overviewBtn.exists
        }

        waitForHittableStable(toggleBtn, description: "Mobile sidebar toggle is hittable", requireEnabled: true, reveal: false, timeout: 5)
        toggleBtn.click()
        let closeSidebarBtn = app.buttons["关闭侧边栏"].firstMatch
        wait("Mobile drawer navigation opens", timeout: 5) {
            closeSidebarBtn.exists && overviewBtn.exists && settingsBtn.exists
        }
        keepScreenshot("Production mobile drawer")

        sendKey(screenshotWindow, XCUIKeyboardKey.escape)
        if !poll(timeout: 1.0, condition: { !closeSidebarBtn.exists }) {
            // First Escape can be consumed by an open hover tooltip.
            sendKey(screenshotWindow, XCUIKeyboardKey.escape)
        }
        wait("Mobile drawer closes on Escape", timeout: 5) {
            !closeSidebarBtn.exists && !sidebarNav.exists && !settingsBtn.exists
        }

        let restoredWidth = resizeMainWindow(toWidth: originalWidth, tolerance: 40)
        XCTAssertGreaterThanOrEqual(restoredWidth, 1000, "Window should restore to desktop width >= 1000px (got \(restoredWidth))")
        wait("Desktop sidebar returns after restoring window width", timeout: 5) {
            sidebarNav.exists && settingsBtn.exists && overviewBtn.exists
                && toggleBtn.exists && toggleBtn.frame.minX > self.screenshotWindow.frame.minX + 100
        }
        waitForElementFrameToSettle(toggleBtn)
    }

    private func openAndCloseHardwareStatus() {
        let hardware = app.buttons.matching(
            NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "本机硬件 · ", "本机硬件 · ")
        ).firstMatch
        waitForHittableStable(hardware, description: "Hardware status button is enabled", requireEnabled: true, reveal: false, timeout: 10)
        hardware.click()
        let refreshBtn = app.buttons["刷新设备"].firstMatch
        expectExists(refreshBtn, timeout: 10)
        click("刷新设备", timeout: 10)
        wait("Hardware refresh completes inside popover", timeout: 15) {
            self.textExists("设备信息已更新") || (refreshBtn.exists && refreshBtn.isEnabled && (self.textExists("处理器") || self.anyTextContains("内存")))
        }
        dismissFloatingNotificationsIfPresent()
        hardware.click()
        wait("Hardware popover closes", timeout: 10) { !refreshBtn.exists }
    }

    private func openAndCloseEngineStatus() {
        let engineStatus = buttonMatching("引擎 · 已停止")
        waitForHittableStable(engineStatus, description: "Engine status button is enabled", requireEnabled: true, reveal: false, timeout: 10)
        engineStatus.click()
        expectText("模型引擎", timeout: 10)
        expectExists(app.buttons["打开服务页"], timeout: 10)
        sendKey(app, XCUIKeyboardKey.escape)
        wait("Engine status popover closes on Escape", timeout: 10) { !self.app.buttons["打开服务页"].exists }

        waitForHittableStable(engineStatus, description: "Engine status button re-opens popover", requireEnabled: true, reveal: false, timeout: 10)
        engineStatus.click()
        expectExists(app.buttons["打开服务页"], timeout: 10)
        click("打开服务页", timeout: 10)
        wait("Engine status popover navigates to Services page", timeout: 10) {
            !self.app.buttons["打开服务页"].exists && self.textExists("受管服务")
        }
    }

    private func openAndEscapePairingDialog() {
        let addBtn = app.buttons["添加远端机器"].firstMatch
        waitForHittableStable(addBtn, description: "Add remote node button is enabled", requireEnabled: true, reveal: false, timeout: 10)
        addBtn.click()
        let closeBtn = app.buttons["关闭"].firstMatch
        expectExists(closeBtn, timeout: 10)
        sendKey(app, XCUIKeyboardKey.escape)
        wait("Pairing modal closes on Escape", timeout: 10) { !closeBtn.exists }
    }

    private func openRealReport(verifyShareCardModal: Bool) {
        let open = app.buttons.matching(
            NSPredicate(
                format: "title BEGINSWITH %@ OR label BEGINSWITH %@ OR title == %@ OR label == %@ OR title CONTAINS %@ OR label CONTAINS %@",
                "打开报告 · ", "打开报告 · ", "Fake E2E Model", "Fake E2E Model", "Fake E2E Model", "Fake E2E Model"
            )
        ).firstMatch
        waitForHittableStable(open, description: "Real report row button exists and becomes hittable", requireEnabled: true, reveal: true, timeout: 20)
        open.click()
        expectText("各类任务表现", timeout: 20)
        expectExists(app.buttons["返回报告列表"], timeout: 10)
        if verifyShareCardModal {
            click("导出测评图")
            let copyImg = app.buttons["复制图片"].firstMatch
            expectExists(copyImg, timeout: 10)
            expectExists(app.buttons["保存 PNG…"], timeout: 10)
            wait("Preview is ready for export", timeout: 10) { copyImg.isEnabled }
            keepScreenshot("Production share card modal")
            click("放大预览")
            expectExists(app.buttons["返回设置"], timeout: 10)
            keepScreenshot("Production enlarged share card")
            sendKey(app, XCUIKeyboardKey.escape)
            expectExists(app.buttons["放大预览"], timeout: 10)
            sendKey(app, XCUIKeyboardKey.escape)
            wait("Share card modal closes on Escape", timeout: 10) { !copyImg.exists }
        }
        keepScreenshot("Production real report")
        click("返回报告列表")
    }

    private func verifyAppearanceLiveLanguageAndAbout() {
        selectTab("通用", timeout: 10)
        let darkSeg = selectSegment("深色", in: contentScrollView, reveal: true)
        wait("Dark theme segment becomes selected", timeout: 5) {
            darkSeg.isSelected || String(describing: darkSeg.value ?? "") == "1"
        }
        let lightSeg = selectSegment("浅色", in: contentScrollView, reveal: true)
        wait("Light theme segment becomes selected", timeout: 5) {
            lightSeg.isSelected || String(describing: lightSeg.value ?? "") == "1"
        }

        selectTab("下载与网络")
        expectText("模型默认下载源", timeout: 10)
        selectTab("桌面与后台")
        expectText("软件更新", timeout: 10)

        selectTab("关于")
        expectText("关于 InferYard Studio")
        click("复制版本信息")
        expectText("已复制版本信息", timeout: 5)
        keepScreenshot("Production about tab")

        selectTab("通用")
        _ = selectSegment("English", in: contentScrollView, reveal: true)
        verifyEnglishMultiPageTour()

        click("Settings")
        selectTab("General", timeout: 10)
        _ = selectSegment("简体中文", in: contentScrollView, reveal: true)
        expectExists(buttonMatching("测评任务"), timeout: 10)
        expectExists(buttonMatching("测评报告"), timeout: 10)
        expectExists(buttonMatching("设置"), timeout: 10)
    }

    private func verifyEnglishMultiPageTour() {
        for nav in ["Overview", "Services & Apps", "Models", "Engines", "Settings"] {
            expectExists(buttonMatching(nav), timeout: 10)
        }

        // Settings: all 5 tabs
        for tab in ["General", "Downloads & Network", "Desktop & Background", "Workspace", "About"] {
            expectTab(tab, timeout: 10)
        }
        expectText("Appearance Mode", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Settings / General")

        selectTab("Downloads & Network", timeout: 10)
        expectText("Default Model Download Source", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Settings / Downloads & Network")

        selectTab("Desktop & Background", timeout: 10)
        expectText("Software Update", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Settings / Desktop & Background")

        selectTab("Workspace", timeout: 10)
        expectText("Workspace Directory", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Settings / Workspace")

        selectTab("About", timeout: 10)
        expectText("About InferYard Studio", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Settings / About")

        // Inference workspace: Overview, Services (Model Services + Apps), Models (3 tabs), Engines
        click("Overview")
        expectExists(app.buttons["Re-Detect"], timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Overview")

        click("Services & Apps")
        expectTab("Model Services", timeout: 10)
        expectText("Managed Service", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Services / Model Services")

        _ = selectTabMatchingPrefix("Apps", timeout: 10)
        wait("English Services Apps tab renders", timeout: 10) {
            self.textExists("No model running")
                || self.textExists("Installed")
                || self.textExists("Available")
                || self.textExists("No client connectors available.")
        }
        assertNoLeakedI18nKeys(page: "English / Services / Apps")
        selectTab("Model Services", timeout: 10)

        click("Models")
        for tab in ["Recommended", "Installed", "Downloadable"] {
            expectTab(tab, timeout: 10)
        }
        selectTab("Recommended", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Models / Recommended")

        selectTab("Installed", timeout: 10)
        expectText("Installed Models", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Models / Installed")

        selectTab("Downloadable", timeout: 10)
        expectText("Downloadable Models", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Models / Downloadable")

        click("Engines")
        expectText("Installed Engines", timeout: 10)
        expectExists(app.buttons["Check Engine Updates"], timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Engines")

        // Benchmark workspace: Benchmarks, Tune, Reports, Leaderboard
        switchWorkspace("Evaluate workspace", timeout: 10)
        for nav in ["Benchmarks", "Tune", "Reports", "Leaderboard"] {
            expectExists(buttonMatching(nav), timeout: 10)
        }

        click("Benchmarks")
        expectTab("Active & Recent", timeout: 10)
        expectTab("Run History", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Benchmarks")

        click("Tune")
        expectTextContaining("Find faster, verified launch settings", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Tune")

        click("Reports")
        expectTab("Benchmark Reports", timeout: 10)
        expectTab("Agent Interaction", timeout: 10)
        expectTab("Tune", timeout: 10)
        assertNoLeakedI18nKeys(page: "English / Reports")

        click("Leaderboard")
        for tab in ["Official Baselines", "Community Aggregates", "Community Runs", "Pelican Gallery"] {
            expectTab(tab, timeout: 10)
        }
        assertNoLeakedI18nKeys(page: "English / Leaderboard")
        keepScreenshot("Production live English")
    }
}
