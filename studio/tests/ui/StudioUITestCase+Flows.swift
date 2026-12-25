import XCTest

extension StudioUITestCase {
    func verifyServiceConnectivity(label: String, screenshotName: String? = nil, timeout: TimeInterval = 120) {
        let moreBtn = app.buttons.matching(
            NSPredicate(
                format: "title == %@ OR label == %@ OR title BEGINSWITH %@ OR label BEGINSWITH %@",
                "更多", "更多", "更多 · ", "更多 · "
            )
        ).firstMatch
        waitForHittableStable(
            moreBtn,
            description: "Managed service overflow button exists and becomes hittable",
            requireEnabled: true,
            reveal: true,
            timeout: 15
        )
        moreBtn.click()
        clickPopoverMenuItem("调用示例", timeout: 10)
        expectText("连通性测试", timeout: 10)
        click("发一条测试请求", timeout: 15)
        let okLine = descendantStartingWith("HTTP 200 · 延迟 "), replyLine = descendantStartingWith("回复：")
        wait("Connectivity test on \(label) returns HTTP 200 and non-empty reply", timeout: timeout) {
            if self.anyTextContains("请求失败：") || self.anyTextContains("HTTP 4") || self.anyTextContains("HTTP 5") {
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

    func stopManagedService(label: String, timeout: TimeInterval = 60) {
        click("停止", timeout: 15)
        click("确认停止", timeout: 15)
        wait("Managed \(label) service stops cleanly", timeout: timeout) {
            self.textExists("暂无运行中的受管服务") && self.textExists("暂无运行实例")
                && !self.buttonMatching("停止").exists
        }
    }

    func openBenchmarkSetup(engineReadyTimeout: TimeInterval = 30, expectModelInitiallyDisabled: Bool = false) {
        clickSectionSwitch("测评工作区", timeout: 10)
        let newBenchBtn = buttonMatching("新建测评"), engineMenu = app.popUpButtons["引擎"].firstMatch, startBtn = buttonMatching("开始测评")
        wait("Benchmarks page renders", timeout: 20) { newBenchBtn.exists || engineMenu.exists || startBtn.exists }
        if newBenchBtn.exists { click("新建测评", timeout: 15) }
        wait("Engine dropdown is ready", timeout: engineReadyTimeout) { engineMenu.exists && engineMenu.isEnabled }
        if expectModelInitiallyDisabled {
            let modelMenu = app.popUpButtons["测评模型"].firstMatch
            if modelMenu.exists { XCTAssertFalse(modelMenu.isEnabled, "Model dropdown must stay disabled until an engine is selected") }
        }
    }

    private func setCheckbox(_ box: XCUIElement, name: String, wanted: String) {
        if String(describing: box.value ?? "") == wanted { return }
        waitForHittableStable(box, description: "\(name) checkbox becomes hittable", requireEnabled: true, reveal: true, timeout: 10)
        box.click()
    }

    func selectOnlyPelicanBundle() {
        let zhCore = app.checkBoxes["zh-core"].firstMatch, zhPelican = app.checkBoxes["zh-svg-pelican"].firstMatch
        expectExists(zhCore, timeout: 10); expectExists(zhPelican, timeout: 10)
        setCheckbox(zhCore, name: "zh-core", wanted: "0")
        setCheckbox(zhPelican, name: "zh-svg-pelican", wanted: "1")
        wait("Only zh-svg-pelican remains selected", timeout: 5) {
            String(describing: zhCore.value ?? "") == "0" && String(describing: zhPelican.value ?? "") == "1"
        }
    }

    func runBenchmarkAndVerifyReport(
        label: String, timeout: TimeInterval, stageFailures: [String] = [],
        configuredScreenshotName: String = "4-Benchmark-Configured", reportScreenshotName: String = "5-Benchmark-Report"
    ) {
        let startBtn = buttonMatching("开始测评")
        wait("Start Benchmark button is enabled", timeout: 20) { startBtn.exists && startBtn.isEnabled }
        keepScreenshot(configuredScreenshotName)
        click("开始测评", timeout: 15)
        let abortedLine = descendantStartingWith("当前任务已中止："), viewReportBtn = app.buttons["查看报告"].firstMatch
        wait("Real \(label) benchmark finishes and exposes View Report", timeout: timeout) {
            if abortedLine.exists {
                XCTFail("Real \(label) benchmark aborted: \(abortedLine.label.isEmpty ? abortedLine.title : abortedLine.label)")
                return true
            }
            for heading in stageFailures where self.textExists(heading) {
                XCTFail("Real \(label) benchmark failed at stage heading: \(heading)"); return true
            }
            return viewReportBtn.exists && viewReportBtn.isEnabled
        }
        click("查看报告", timeout: 20)
        expectText("各类任务表现", timeout: 30)
        expectExists(app.buttons["返回报告列表"].firstMatch, timeout: 15)
        keepScreenshot(reportScreenshotName)
    }

    func findLlamaServerHasMetal(under root: URL) -> Bool? {
        let fm = FileManager.default
        guard let enumerator = fm.enumerator(at: root, includingPropertiesForKeys: nil) else { return nil }
        for case let fileURL as URL in enumerator where fileURL.lastPathComponent == "llama-server" {
            let resolved = fileURL.resolvingSymlinksInPath()
            var isDir: ObjCBool = false
            guard fm.fileExists(atPath: resolved.path, isDirectory: &isDir), !isDir.boolValue else { continue }
            return fm.fileExists(atPath: resolved.deletingLastPathComponent().appendingPathComponent("libggml-metal.dylib").path)
        }
        return nil
    }
}
