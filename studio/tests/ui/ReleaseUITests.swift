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
        switchWorkspace("测评工作区", timeout: 10)
        click("报告")
        expectTab("测评报告", timeout: 10)
        openRealReport(verifyShareCardModal: true)

        switchWorkspace("推理工作区", timeout: 10)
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
        click("服务")
        expectText("受管服务")
        openAndEscapePairingDialog()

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

        switchWorkspace("测评工作区", timeout: 10)
        click("报告")
        openRealReport(verifyShareCardModal: false)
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
        expectExists(buttonMatching("Overview"), timeout: 10)
        expectExists(buttonMatching("Services"), timeout: 10)
        expectExists(buttonMatching("Models"), timeout: 10)
        expectExists(buttonMatching("Engines"), timeout: 10)
        expectExists(buttonMatching("Settings"), timeout: 10)
        for tab in ["General", "Downloads & Network", "Desktop & Background", "Workspace", "About"] {
            expectTab(tab, timeout: 10)
        }
        for leaked in ["nav.benchmarks", "settings.language.", "settings.appearance.", "settings.tab.", "workspace.inference", "client."] {
            let raw = app.descendants(matching: .any).matching(
                NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", leaked, leaked)
            ).firstMatch
            XCTAssertFalse(raw.exists, "Raw i18n key prefix \(leaked) must not leak in English mode")
        }
        switchWorkspace("Benchmark workspace", timeout: 10)
        expectExists(buttonMatching("Benchmarks"), timeout: 10)
        expectExists(buttonMatching("Reports"), timeout: 10)
        keepScreenshot("Production live English")

        click("Settings")
        selectTab("General")
        _ = selectSegment("简体中文", in: contentScrollView, reveal: true)
        expectExists(buttonMatching("测评"), timeout: 10)
        expectExists(buttonMatching("报告"), timeout: 10)
        expectExists(buttonMatching("设置"), timeout: 10)
    }
}
