import Darwin
import Metal
import XCTest

@MainActor
final class EnginesRealUITests: StudioUITestCase {
    override var failureScreenshotName: String { "Failed real Engines window" }

    override func setUpWithError() throws {
        try launchStudioApp(
            appEnvKey: "INFERYARD_ENGINES_UI_APP",
            homeEnvKey: "INFERYARD_ENGINES_UI_HOME",
            skipReason: "EnginesRealUITests requires run_engines.py",
            hostLockDirEnvKey: "INFERYARD_ENGINES_UI_HOST_LOCK_DIR",
            extraEnvKeys: ["INFERYARD_ENGINE_UPDATE_GITHUB_API", "INFERYARD_ENGINE_UPDATE_PYPI_API"]
        )
    }

    func testAllSupportedEnginesUpgradeAndRun() {
        let env = ProcessInfo.processInfo.environment
        let rawEngines = env["INFERYARD_ENGINES_UI_ENGINES"] ?? "llama-cpp,mlx-lm,vllm,polystrata"
        let enabled = Set(rawEngines.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) })
        let polystrataModel = env["INFERYARD_ENGINES_UI_POLYSTRATA_MODEL"] ?? ""

        click("模型")
        selectTab("已安装", timeout: 15)
        expectText("已安装的模型", timeout: 25)
        if enabled.contains("llama-cpp") {
            expectInstalledModelCard(title: "SmolLM2-135M-Instruct-Q4_K_M.gguf", format: "GGUF", timeout: 20)
        }
        if enabled.contains("mlx-lm") {
            expectInstalledModelCard(title: "smollm2-mlx", format: "目录模型", timeout: 20)
        }
        if enabled.contains("vllm") {
            expectInstalledModelCard(title: "smollm2-hf", format: "目录模型", timeout: 20)
        }
        if enabled.contains("polystrata") && !polystrataModel.isEmpty {
            expectInstalledModelCard(title: polystrataModel, format: "PolyStrata 模型包", timeout: 20)
        }

        click("引擎")
        expectText("已安装的引擎", timeout: 20)
        expectText("可下载引擎", timeout: 15)
        wait("oMLX catalog entry appears", timeout: 15) {
            self.buttonMatching("版本与地址 · omlx").exists || self.textExists("oMLX")
        }

        wait("All staged engines finish initial verification", timeout: 90) {
            self.textExists("已核验") && !self.textExists("核验中") && !self.anyTextContains("正在核验")
        }

        click("检查引擎更新", timeout: 30)

        // llama-cpp is the benchmark engine on Metal-less VM runners, where the single
        // pelican case can decode the full ~8k-token budget in ~720s on 3 vCPUs.
        let targets: [(family: String, engineName: String, prefix: String, modelOption: String, upgradeTimeout: TimeInterval, startTimeout: TimeInterval, benchTimeout: TimeInterval)] = [
            ("llama-cpp", "llama.cpp · PrismML · b10743", "llama.cpp · PrismML · ", "SmolLM2-135M-Instruct-Q4_K_M.gguf · GGUF", 300, 120, 1200),
            ("mlx-lm", "mlx-lm · 0.31.1", "mlx-lm · ", "smollm2-mlx · 目录模型", 300, 180, 720),
            ("vllm", "vLLM · 0.31.0+cpu", "vLLM · ", "smollm2-hf · 目录模型", 600, 240, 720),
            ("polystrata", "PolyStrata · v0.2.20-poly.4", "PolyStrata · ", "\(polystrataModel) · PolyStrata", 900, 360, 1200),
        ]
        for target in targets where enabled.contains(target.family) {
            let btnLabel = "更新 \(target.engineName)"
            wait("One-click update button appears for \(target.family)", timeout: 45) {
                let btn = self.buttonMatching(btnLabel)
                return btn.exists && btn.isEnabled
            }
        }
        keepScreenshot("1-Library-Updates-Detected")

        for target in targets where enabled.contains(target.family) {
            runOneClickUpgrade(family: target.family, engineName: target.engineName, timeout: target.upgradeTimeout)
        }
        keepScreenshot("2-Library-All-Engines-Upgraded")

        let runnable = targets.filter { enabled.contains($0.family) && ($0.family != "polystrata" || !polystrataModel.isEmpty) }
        if !runnable.isEmpty {
            click("服务")
            expectText("受管服务", timeout: 15)
            for target in runnable {
                verifyStandaloneService(
                    label: target.family,
                    modelOption: target.modelOption,
                    enginePrefix: target.prefix,
                    excludedEngine: target.engineName,
                    startTimeout: target.startTimeout
                )
            }
        }

        let benchOrder = hasNativeAppleMetalGPU()
            ? ["mlx-lm", "llama-cpp", "vllm", "polystrata"]
            : ["llama-cpp", "mlx-lm", "vllm", "polystrata"]
        if let chosen = benchOrder.compactMap({ fam in runnable.first(where: { $0.family == fam }) }).first {
            cleanWorkspaceArtifactsFromSettings()
            verifyBenchmarkRun(
                family: chosen.family,
                enginePrefix: chosen.prefix,
                excludedEngine: chosen.engineName,
                modelOption: chosen.modelOption,
                timeout: chosen.benchTimeout
            )
        }
    }

    private func runOneClickUpgrade(family: String, engineName: String, timeout: TimeInterval) {
        let btnLabel = "更新 \(engineName)"
        click(btnLabel, timeout: 20)
        wait("Engine \(family) finishes one-click upgrade and re-verifies", timeout: timeout) {
            if self.anyTextContains("更新失败") || self.anyTextContains("升级失败") || self.anyTextContains("安装失败") {
                XCTFail("One-click upgrade failed for \(family)")
                return true
            }
            let stillBusy = self.buttonMatching(btnLabel).exists
                || self.textExists("更新中…")
                || self.textExists("核验中")
                || self.anyTextContains("正在核验")
            if stillBusy { return false }
            if self.textExists("不可用") {
                XCTFail("Upgraded engine \(family) became ineligible (不可用)")
                return true
            }
            if family == "llama-cpp" {
                return self.textExists("llama.cpp")
                    && self.anyTextContains("PrismML")
                    && !self.anyTextContains("b10743")
                    && self.textExists("已核验")
            }
            return self.textExists("已核验")
        }
        if family == "polystrata" {
            let expandLabel = "展开 PolyStrata 的全部版本（共 2 个）"
            if buttonMatching(expandLabel).exists {
                click(expandLabel, timeout: 10)
            }
            let unlinkLabel = "移除引擎关联 · \(engineName)"
            if buttonMatching(unlinkLabel).exists {
                click(unlinkLabel, timeout: 15)
                wait("Pre-upgrade PolyStrata installation is unlinked", timeout: 15) {
                    !self.buttonMatching(unlinkLabel).exists
                }
            }
        }
    }

    private func verifyStandaloneService(
        label: String,
        modelOption: String,
        enginePrefix: String,
        excludedEngine: String?,
        startTimeout: TimeInterval
    ) {
        click("启动模型", timeout: 20)
        expectText("启动模型服务", timeout: 10)
        chooseMenuPrefixOption(menuLabel: "引擎", prefix: enginePrefix, excluding: excludedEngine, timeout: 20)
        chooseMenuOption(menuLabel: "模型", exactItem: modelOption, timeout: 15)
        click("启动服务", timeout: 15)
        waitForManagedServiceRunning(label: label, timeout: startTimeout)
        keepScreenshot("3-Services-\(label)-Running")
        verifyManagedServiceConnectivity(label: label)
        stopManagedService(label: label)
    }

    private func verifyManagedServiceConnectivity(label: String, timeout: TimeInterval = 120) {
        let direct = buttonMatching("调用示例")
        if direct.exists && direct.isEnabled {
            verifyServiceConnectivity(label: label, timeout: timeout)
            return
        }
        let moreBtn = app.buttons.matching(
            NSPredicate(format: "title == %@ OR label == %@ OR title BEGINSWITH %@ OR label BEGINSWITH %@",
                        "更多", "更多", "更多 · ", "更多 · ")
        ).firstMatch
        wait("Managed service overflow button exists and is hittable", timeout: 15) {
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
        closeDrawer(closeLabel: "关闭调用示例", markerText: "连通性测试")
    }

    private func cleanWorkspaceArtifactsFromSettings() {
        click("设置", timeout: 15)
        expectTab("通用", timeout: 10)
        click("清理测评产物", timeout: 15)
        click("确认清理", timeout: 15)
        expectText("已清理工作区测评产物", timeout: 15)
        let confirmBtn = buttonMatching("确认清理")
        let cleanBtn = buttonMatching("清理测评产物")
        wait("Workspace cleanup finishes and dialog closes", timeout: 15) {
            !confirmBtn.exists && cleanBtn.exists && cleanBtn.isEnabled
        }
    }

    private func verifyBenchmarkRun(
        family: String,
        enginePrefix: String,
        excludedEngine: String?,
        modelOption: String,
        timeout: TimeInterval
    ) {
        openBenchmarkSetup(engineReadyTimeout: 30)
        for bundle in ["zh-core", "zh-svg-pelican", "zh-os-ops"] {
            expectExists(app.checkBoxes[bundle].firstMatch, timeout: 15)
        }
        chooseMenuPrefixOption(
            menuLabel: "引擎",
            prefix: enginePrefix,
            excluding: excludedEngine,
            expectedBackendBadge: { [self] display in
                self.expectedBenchmarkBackendBadge(family: family, displayName: display)
            },
            timeout: 20
        )
        chooseMenuOption(menuLabel: "测评模型", exactItem: modelOption, timeout: 15)
        selectOnlyPelicanBundle()
        runBenchmarkAndVerifyReport(
            label: family,
            timeout: timeout,
            stageFailures: ["配置测评失败", "连接并核验服务失败", "模型服务失败", "运行未完成"]
        )
    }

    private func hasNativeAppleMetalGPU() -> Bool {
        var vmm: Int32 = 0
        var size = MemoryLayout<Int32>.size
        if sysctlbyname("kern.hv_vmm_present", &vmm, &size, nil, 0) == 0 && vmm != 0 {
            return false
        }
        guard let device = MTLCreateSystemDefaultDevice() else { return false }
        let name = device.name
        return name.hasPrefix("Apple")
            && !name.localizedCaseInsensitiveContains("paravirt")
            && !name.localizedCaseInsensitiveContains("virtual")
    }

    private func expectedBenchmarkBackendBadge(family: String, displayName: String) -> String {
        if family == "vllm" && displayName.lowercased().contains("+cpu") {
            return "CPU"
        }
        if family == "llama-cpp" {
            let home = ProcessInfo.processInfo.environment["INFERYARD_ENGINES_UI_HOME"] ?? ""
            let enginesRoot = URL(fileURLWithPath: home)
                .deletingLastPathComponent()
                .appendingPathComponent("workspace/engines", isDirectory: true)
            let fm = FileManager.default
            var foundHasMetal: Bool?
            if let children = try? fm.contentsOfDirectory(
                at: enginesRoot,
                includingPropertiesForKeys: [.isDirectoryKey],
                options: [.skipsHiddenFiles]
            ) {
                for child in children.sorted(by: { $0.lastPathComponent < $1.lastPathComponent })
                where child.lastPathComponent.hasPrefix("llama-cpp") {
                    let receiptURL = child.appendingPathComponent(".inferyard-managed-engine.json")
                    guard let data = try? Data(contentsOf: receiptURL),
                          let doc = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
                          (doc["install_mode"] as? String) == "binary",
                          let ver = doc["version"] as? String,
                          !ver.isEmpty,
                          !ver.contains("b10743") else {
                        continue
                    }
                    foundHasMetal = findLlamaServerHasMetal(under: child)
                    if foundHasMetal != nil { break }
                }
            }
            XCTAssertNotNil(foundHasMetal, "Upgraded llama-server binary must exist under \(enginesRoot.path)")
            return (foundHasMetal == true) ? "GPU · Metal" : "CPU"
        }
        return "GPU · Metal"
    }

    private func activeScrollContainer() -> XCUIElement {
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

    private func clickPopoverMenuItem(_ title: String, timeout: TimeInterval = 10) {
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
}
