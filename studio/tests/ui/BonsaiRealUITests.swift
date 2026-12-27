import XCTest

@MainActor
final class BonsaiRealUITests: StudioUITestCase {
    override var failureScreenshotName: String { "Failed real Bonsai window" }

    override func setUpWithError() throws {
        try launchStudioApp(
            appEnvKey: "INFERYARD_BONSAI_UI_APP",
            homeEnvKey: "INFERYARD_BONSAI_UI_HOME",
            skipReason: "Local Bonsai real UI E2E requires run_bonsai.py",
            hostLockDirEnvKey: "INFERYARD_BONSAI_UI_HOST_LOCK_DIR"
        )
    }

    func testRealBonsaiStudioLifecycle() {
        let env = ProcessInfo.processInfo.environment
        let chosenModel = env["INFERYARD_BONSAI_UI_MODEL"] ?? ""
        XCTAssertFalse(chosenModel.isEmpty, "INFERYARD_BONSAI_UI_MODEL must be set")
        let allModels = (env["INFERYARD_BONSAI_UI_ALL_MODELS"] ?? chosenModel)
            .split(separator: ",")
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
        let enginePrefix = env["INFERYARD_BONSAI_UI_ENGINE_PREFIX"] ?? "llama.cpp · PrismML · "
        let engineHint = enginePrefix.hasSuffix(" · ") ? String(enginePrefix.dropLast(3)) : enginePrefix
        let modelOption = chosenModel

        click("模型")
        selectTab("已安装", timeout: 15)
        expectText("已安装的模型", timeout: 25)
        for modelFile in allModels {
            expectInstalledModelCard(title: modelFile, format: "GGUF", timeout: 25)
        }

        click("引擎")
        expectText("已安装的引擎", timeout: 15)
        wait("PrismML llama-cpp engine is verified", timeout: 90) {
            self.anyTextContains(engineHint)
                && self.textExists("已核验")
                && !self.textExists("核验中")
                && !self.anyTextContains("正在核验")
        }
        keepScreenshot("1-Library-Bonsai-Verified")

        click("服务与应用")
        expectText("受管服务", timeout: 15)
        click("启动模型", timeout: 20)
        expectText("启动模型服务", timeout: 10)
        chooseMenuPrefixOption(menuLabel: "引擎", prefix: enginePrefix, timeout: 20)
        chooseMenuOption(menuLabel: "模型", exactItem: modelOption, timeout: 20)
        expectText("内存余量预估", timeout: 10)
        XCTAssertFalse(
            anyTextContains("可用内存不足"),
            "Bonsai PTQ1_0/PQ2_0 resident memory estimate must not falsely block launch"
        )
        click("启动服务", timeout: 15)

        waitForManagedServiceRunning(label: "Bonsai", timeout: 180)
        keepScreenshot("2-Services-Bonsai-Running")
        verifyServiceConnectivity(label: "Bonsai", screenshotName: "3-Services-Bonsai-Connectivity-OK")

        let measuredRSSPred = NSPredicate(
            format: "label MATCHES %@ OR title MATCHES %@",
            ".*([3-9]|[1-9][0-9]+)(\\.[0-9]+)? GiB · 实测.*",
            ".*([3-9]|[1-9][0-9]+)(\\.[0-9]+)? GiB · 实测.*"
        )
        wait("Managed Bonsai card reports real multi-GiB measured RSS", timeout: 15) {
            self.app.descendants(matching: .any).matching(measuredRSSPred).firstMatch.exists
        }
        stopManagedService(label: "Bonsai")

        openBenchmarkSetup(engineReadyTimeout: 30, expectModelInitiallyDisabled: true)
        let expectedBadge = expectedStagedBonsaiBackendBadge()
        chooseMenuPrefixOption(
            menuLabel: "引擎",
            prefix: enginePrefix,
            expectedBackendBadge: { _ in expectedBadge },
            timeout: 20
        )
        chooseMenuOption(menuLabel: "测评模型", exactItem: modelOption, timeout: 15)
        selectOnlyPelicanBundle()
        runBenchmarkAndVerifyReport(
            label: "Bonsai",
            timeout: 600,
            configuredScreenshotName: "4-Benchmark-Bonsai-Configured",
            reportScreenshotName: "5-Benchmark-Bonsai-Report"
        )
    }

    private func expectedStagedBonsaiBackendBadge() -> String {
        let home = ProcessInfo.processInfo.environment["INFERYARD_BONSAI_UI_HOME"] ?? ""
        let enginesRoot = URL(fileURLWithPath: home)
            .deletingLastPathComponent()
            .appendingPathComponent("workspace/engines", isDirectory: true)
        let foundHasMetal = findLlamaServerHasMetal(under: enginesRoot)
        XCTAssertNotNil(foundHasMetal, "Staged Bonsai llama-server binary must exist under \(enginesRoot.path)")
        return (foundHasMetal == true) ? "GPU · Metal" : "CPU"
    }
}
