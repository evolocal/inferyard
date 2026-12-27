import XCTest

@MainActor
final class PolystrataRealUITests: StudioUITestCase {
    override var failureScreenshotName: String { "Failed real PolyStrata window" }

    override func setUpWithError() throws {
        try launchStudioApp(
            appEnvKey: "INFERYARD_POLYSTRATA_UI_APP",
            homeEnvKey: "INFERYARD_POLYSTRATA_UI_HOME",
            skipReason: "Local PolyStrata real UI E2E requires run_polystrata.py",
            hostLockDirEnvKey: "INFERYARD_POLYSTRATA_UI_HOST_LOCK_DIR"
        )
    }

    func testRealPolystrataStudioLifecycle() {
        let expectedModel = ProcessInfo.processInfo.environment["INFERYARD_POLYSTRATA_UI_MODEL"] ?? ""

        click("模型")
        selectTab("已安装", timeout: 15)
        expectText("已安装的模型", timeout: 20)
        if !expectedModel.isEmpty {
            expectInstalledModelCard(title: expectedModel, format: "PolyStrata 模型包", timeout: 20)
        }
        XCTAssertFalse(
            anyTextContains("mtp-"),
            "Auxiliary MTP GGUF under polystrata-data/mtp must not leak as a standalone model"
        )
        click("引擎")
        expectText("已安装的引擎", timeout: 15)
        wait("PolyStrata engine is verified", timeout: 60) {
            self.anyTextContains("PolyStrata") && self.textExists("已核验")
        }
        keepScreenshot("1-Library-Engines-Verified")

        click("服务与应用")
        expectText("受管服务", timeout: 15)
        click("启动模型", timeout: 20)
        expectText("启动模型服务", timeout: 10)
        expectText("内存余量预估", timeout: 10)
        XCTAssertFalse(
            anyTextContains("可用内存不足"),
            "PolyStrata strata_pack resident memory estimate must not falsely block launch"
        )
        click("启动服务", timeout: 10)
        waitForManagedServiceRunning(label: "PolyStrata", timeout: 300)
        keepScreenshot("2-Services-Running")
        verifyServiceConnectivity(label: "PolyStrata", screenshotName: "3-Services-Connectivity-OK")

        wait("Managed PolyStrata card reports real multi-GiB worker memory", timeout: 15) {
            !self.anyTextContains("0.0 GiB") && !self.anyTextContains("0.1 GiB")
        }
        stopManagedService(label: "PolyStrata")

        openBenchmarkSetup(engineReadyTimeout: 60, expectModelInitiallyDisabled: true)
        let polyPred = NSPredicate(
            format: "label CONTAINS[c] %@ OR title CONTAINS[c] %@",
            "PolyStrata", "PolyStrata"
        )
        let picked = selectPopUpMatchingOption(menuLabel: "引擎", predicate: polyPred, timeout: 60)
        let expectedPolyValue = picked.matchedRow ? picked.label : "[GPU · Metal] \(picked.label)"
        XCTAssertTrue(
            expectedPolyValue.hasPrefix("[GPU · Metal] ") && expectedPolyValue.localizedCaseInsensitiveContains("PolyStrata"),
            "Expected [GPU · Metal] PolyStrata option in 引擎, got \(expectedPolyValue)"
        )
        let engineTrigger = app.popUpButtons["引擎"].firstMatch
        wait("Engine dropdown reflects \(expectedPolyValue)", timeout: 5) {
            engineTrigger.exists && String(describing: engineTrigger.value ?? "") == expectedPolyValue
        }
        let startBtn = buttonMatching("开始测评")
        wait("Benchmark configuration stage is ready", timeout: 60) {
            startBtn.exists && startBtn.isEnabled
        }
        let reasoningSwitch = app.checkBoxes["开启思考模式"].firstMatch
        expectExists(reasoningSwitch, timeout: 10)
        revealIfNeeded(reasoningSwitch)
        if String(describing: reasoningSwitch.value ?? "") != "1" {
            reasoningSwitch.click()
        }
        wait("Launch summary reflects enabled thinking mode", timeout: 5) {
            self.anyTextContains("思考模式：开启")
        }
        selectOnlyPelicanBundle()
        runBenchmarkAndVerifyReport(label: "PolyStrata", timeout: 1200)
    }
}
