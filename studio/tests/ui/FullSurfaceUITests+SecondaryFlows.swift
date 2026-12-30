import AppKit
import XCTest

@MainActor
extension FullSurfaceUITests {
    // MARK: - Phase 3: Benchmarks, Reports, Compare & Share Card

    func verifyBenchmarksAndReports() {
        verifyBenchmarksPage()
        verifyReportsAndCompare()
    }

    private func verifyBenchmarksPage() {
        navigateSidebar("测评任务", workspace: "模型测评工作区")
        selectTab("运行历史", timeout: 15)
        let histSearch = waitForInputField(labeled: "搜索模型、题集或运行 ID…", timeout: 10)
        focusAndType(histSearch, "hist-run-1", clearFirst: true)
        expectTextContaining("Demo-Small", timeout: 10)

        let histRow = app.tableRows.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", "hist-run-1", "hist-run-1")).firstMatch
        waitForHittableStable(histRow, description: "Seeded hist-run-1 history row exists and is hittable", requireEnabled: false, reveal: true, timeout: 15)
        histRow.click()
        wait("History detail drawer opens", timeout: 10) {
            self.textExists("运行目录") || self.textExists("独立运行")
        }
        closeDrawer(closeLabel: "关闭运行详情", markerText: "运行目录")
        focusAndType(histSearch, "", clearFirst: true)

        selectTab("当前任务", timeout: 15)
        openBenchmarkSetup(engineReadyTimeout: 30)
        chooseMenuPrefixOption(
            menuLabel: "引擎",
            prefix: Self.fakeEngineName,
            expectedBackendBadge: { _ in "GPU · Metal" },
            timeout: 20
        )

        selectTab("Agent 交互", timeout: 15)
        chooseMenuOption(menuLabel: "测评模型", exactItem: Self.longCtxModelOption, timeout: 20)
        for tier in ["128K", "200K（默认）", "256K"] {
            _ = selectSegment(tier, reveal: true, timeout: 10)
        }

        selectTab("调优", timeout: 15)
        _ = selectSegment("调参数", reveal: true, timeout: 10)
        expectText("llama.cpp 自动调优", timeout: 10)
        _ = selectSegment("选组合", reveal: true, timeout: 10)

        selectTab("常规测评", timeout: 15)
        chooseMenuOption(menuLabel: "测评模型", exactItem: Self.smallModelOption, timeout: 20)
        selectOnlyPelicanBundle()
        runBenchmarkAndVerifyReport(
            label: "fake llama-server pelican",
            timeout: 120,
            configuredScreenshotName: "6-Benchmark-Configured",
            reportScreenshotName: "7-Benchmark-Pelican-Report"
        )
        click("返回报告列表", timeout: 15)
    }

    private func verifyReportsAndCompare() {
        navigateSidebar("测评报告", workspace: "模型测评工作区")

        selectTab("Agent 交互", timeout: 15)
        let agentRow = app.tableRows.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", "agent-demo-1", "agent-demo-1")).firstMatch
        waitForHittableStable(agentRow, description: "Seeded agent-demo-1 row exists and is hittable", requireEnabled: false, reveal: true, timeout: 15)
        agentRow.click()
        click("查看结果", timeout: 15)
        expectExists(buttonMatching("返回历史任务"), timeout: 15)
        verifyAgentShareCardModal()
        click("返回历史任务", timeout: 15)

        selectTab("调优", timeout: 15)
        let sweepBtn = app.buttons.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", Self.smallModelName, Self.smallModelName)).firstMatch
        waitForHittableStable(sweepBtn, description: "Seeded sweep-demo-1 row exists and is hittable", requireEnabled: true, reveal: true, timeout: 15)
        sweepBtn.click()
        expectExists(buttonMatching("返回调优批次"), timeout: 15)
        click("返回调优批次", timeout: 15)

        selectTab("测评报告", timeout: 15)
        verifyCreateReportFromHistory()
        verifyReportDetailCommunityPushAndShareCard()
        verifyReportCompare()
    }

    private func verifyAgentShareCardModal() {
        click("导出测评图", timeout: 15)
        let copyImg = buttonMatching("复制图片")
        let zoomBtn = buttonMatching("放大预览")
        expectExists(copyImg, timeout: 10)
        expectExists(buttonMatching("保存 PNG…"), timeout: 10)
        wait("Agent Share Card preview finishes rendering", timeout: 20) {
            copyImg.exists && copyImg.isEnabled && zoomBtn.exists && zoomBtn.isEnabled
        }
        click("复制图片", timeout: 10)
        dismissFloatingNotificationsIfPresent()
        click("放大预览", timeout: 10)
        expectExists(buttonMatching("返回设置"), timeout: 10)
        keepScreenshot("7b-Agent-Share-Card-Enlarged")
        sendKey(app, .escape)
        wait("First Escape exits Agent Share Card enlarged preview", timeout: 10) {
            zoomBtn.exists && !self.buttonMatching("返回设置").exists
        }
        sendKey(app, .escape)
        wait("Second Escape closes Agent Share Card dialog", timeout: 10) {
            !copyImg.exists && !zoomBtn.exists
        }
    }

    private func reportDirectoryIDs() -> Set<String> {
        guard let ws = ProcessInfo.processInfo.environment["INFERYARD_FULL_UI_WORKSPACE"], !ws.isEmpty else {
            return []
        }
        let reportsDir = URL(fileURLWithPath: ws).appendingPathComponent("reports")
        guard let entries = try? FileManager.default.contentsOfDirectory(at: reportsDir, includingPropertiesForKeys: nil) else {
            return []
        }
        return Set(entries.filter {
            FileManager.default.fileExists(atPath: $0.appendingPathComponent("studio.json").path)
        }.map(\.lastPathComponent))
    }

    private func verifyCreateReportFromHistory() {
        let beforeIDs = reportDirectoryIDs()
        click("从历史运行生成报告", timeout: 15)
        var targetCheck: XCUIElement?
        wait("Create-report drawer exposes selectable history run checkbox", timeout: 15) {
            let scope = self.app.dialogs.allElementsBoundByIndex.last(where: { $0.exists && !$0.frame.isEmpty }) ?? self.app!
            let cb = scope.checkBoxes.firstMatch
            if cb.exists && cb.isEnabled { targetCheck = cb; return true }
            return false
        }
        guard let anyCheck = targetCheck else { XCTFail("Missing run checkbox in Create-report drawer"); return }
        waitForHittableStable(anyCheck, description: "History run checkbox is hittable", requireEnabled: true, reveal: true, timeout: 10)
        anyCheck.click()

        let drawerScope = app.dialogs.allElementsBoundByIndex.last(where: { $0.exists && !$0.frame.isEmpty }) ?? app!
        let createBtn = drawerScope.buttons.matching(NSPredicate(format: "title == %@ OR label == %@", "生成报告", "生成报告")).firstMatch
        waitForHittableStable(createBtn, description: "Create-report submit button becomes enabled and hittable", requireEnabled: true, reveal: true, timeout: 10)
        createBtn.click()

        var createdID = ""
        wait("Create-report drawer closes and new report is written and listed", timeout: 30) {
            if self.textExists("生成报告失败") {
                XCTFail("Creating manual report from history failed")
                return true
            }
            if !beforeIDs.isEmpty {
                let added = self.reportDirectoryIDs().subtracting(beforeIDs)
                if let first = added.sorted().first {
                    createdID = first
                    return !anyCheck.exists && (self.buttonMatching("打开报告 · \(first)").exists || self.anyTextContains(first))
                }
                return false
            }
            return !anyCheck.exists && self.textExists("报告已生成")
        }
        if !createdID.isEmpty {
            expectExists(buttonMatching("打开报告 · \(createdID)"), timeout: 15)
        }
        dismissFloatingNotificationsIfPresent()
    }

    private func verifyReportDetailCommunityPushAndShareCard() {
        let repSearch = waitForInputField(labeled: "搜索模型、引擎、题集或报告 ID…", timeout: 10)
        focusAndType(repSearch, "rep-alpha", clearFirst: true)
        let repBtn = buttonMatching("打开报告 · rep-alpha")
        waitForHittableStable(repBtn, description: "Seeded rep-alpha report row exists and is hittable", requireEnabled: true, reveal: true, timeout: 15)
        repBtn.click()
        expectText("各类任务表现", timeout: 20)
        expectText("逐题结果", timeout: 15)
        expectText("共 4 题", timeout: 10)

        let instRow = app.tableRows.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", "inst-01", "inst-01")).firstMatch
        let mathFailRow = app.tableRows.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", "math-02", "math-02")).firstMatch
        let qaRow = app.tableRows.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", "qa-01", "qa-01")).firstMatch

        _ = selectSegment("通过", reveal: true, timeout: 15)
        wait("Pass filter narrows to 2 passing cases", timeout: 10) {
            self.textExists("2 / 共 4 题") && instRow.exists && !mathFailRow.exists
        }
        _ = selectSegment("未通过", reveal: true, timeout: 8)
        wait("Fail filter narrows to 1 failing case", timeout: 10) {
            self.textExists("1 / 共 4 题") && mathFailRow.exists && !instRow.exists
        }
        _ = selectSegment("无法评分", reveal: true, timeout: 8)
        wait("Unscorable filter narrows to 1 unscorable case", timeout: 10) {
            self.textExists("1 / 共 4 题") && qaRow.exists && !instRow.exists
        }
        _ = selectSegment("全部", reveal: true, timeout: 8)
        wait("All filter restores all 4 cases", timeout: 10) {
            self.textExists("共 4 题") && instRow.exists
        }

        waitForHittableStable(instRow, description: "Case row inst-01 is hittable", requireEnabled: false, reveal: true, timeout: 15)
        instRow.click()
        wait("Case detail dialog shows prompt and response for inst-01", timeout: 10) {
            self.anyTextContains("请用两句话总结") && self.anyTextContains("本地推理可保护隐私")
        }
        keepScreenshot("8b-Report-Case-Detail")
        sendKey(app, .escape)
        wait("Case detail dialog closes on Escape", timeout: 10) {
            !self.anyTextContains("请用两句话总结") && !self.textExists("题目详情")
        }

        click("推送到社区", timeout: 20)
        wait("Community push succeeds against local stub", timeout: 25) {
            self.textExists("已推送到社区") || self.textExists("此结果已推送")
        }
        keepScreenshot("8-Report-Detail-Pushed")

        click("导出测评图", timeout: 15)
        expectText("导出测评图", timeout: 10)
        _ = selectSegment("深色", reveal: true, timeout: 10)
        _ = selectSegment("浅色", reveal: true, timeout: 10)
        toggleCheckbox("隐藏硬件信息", timeout: 8)
        toggleCheckbox("隐藏硬件信息", timeout: 8)
        wait("Share card preview finishes rendering", timeout: 20) {
            let zoomBtn = self.buttonMatching("放大预览")
            return zoomBtn.exists && zoomBtn.isEnabled
        }
        click("放大预览", timeout: 10)
        expectExists(buttonMatching("返回设置"), timeout: 10)
        sendKey(app, .escape)
        expectExists(buttonMatching("放大预览"), timeout: 10)
        sendKey(app, .escape)
        wait("Share card dialog closes on second Escape", timeout: 10) { !self.buttonMatching("放大预览").exists }

        click("返回报告列表", timeout: 15)
        let listSearch = waitForInputField(labeled: "搜索模型、引擎、题集或报告 ID…", timeout: 10)
        focusAndType(listSearch, "", clearFirst: true)
    }

    private func verifyReportCompare() {
        click("跨机对比", timeout: 15)
        expectText("跨机器实测报告同屏并排对比", timeout: 15)
        click("开始对比", timeout: 15)
        expectText("质量通过率", timeout: 20)
        expectText("逐题明细并排核对", timeout: 15)
        keepScreenshot("9-Report-Compare")
        click("返回报告列表", timeout: 15)
    }

    // MARK: - Phase 3b: Optimize & Auto-Tune

    func waitForSegmentControl(_ name: String, timeout: TimeInterval = 10) -> XCUIElement {
        let pred = NSPredicate(format: "title == %@ OR label == %@", name, name)
        let candidates = [
            app.radioButtons.matching(pred).firstMatch,
            app.tabs.matching(pred).firstMatch,
            app.buttons.matching(pred).firstMatch,
        ]
        var found = candidates[0]
        wait("Segment \(name) exists", timeout: timeout) {
            for candidate in candidates where candidate.exists {
                found = candidate
                return true
            }
            return false
        }
        return found
    }

    private func toggleControlElement(_ label: String, in scope: XCUIElement? = nil) -> XCUIElement {
        let root = scope ?? app!
        let pred = NSPredicate(format: "title == %@ OR label == %@", label, label)
        let box = root.checkBoxes.matching(pred).firstMatch
        if box.exists { return box }
        return root.switches.matching(pred).firstMatch
    }

    private func setToggleControl(_ label: String, checked: Bool, timeout: TimeInterval = 10) {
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
        if isControlSelected(target) != checked {
            waitForElementFrameToSettle(target)
            target.click()
            wait("Toggle \(label) becomes \(checked ? "checked" : "unchecked")", timeout: timeout) {
                self.isControlSelected(target) == checked
            }
        }
    }

    func verifyOptimizeAutoTunePage() {
        navigateSidebar("自动调优", workspace: "模型测评工作区")
        expectText("自动为当前设备寻找更快、更稳的启动参数；完成正式测评后可一键上传社区榜单。", timeout: 15)

        _ = selectSegment("选组合", reveal: true, timeout: 10)
        _ = selectSegment("调参数", reveal: true, timeout: 10)

        let engMenu = app.popUpButtons["引擎"].firstMatch
        wait("Optimize engine menu is ready", timeout: 20) { engMenu.exists && engMenu.isEnabled }
        if !String(describing: engMenu.value ?? "").contains(Self.fakeEngineName) {
            chooseMenuPrefixOption(
                menuLabel: "引擎",
                prefix: Self.fakeEngineName,
                expectedBackendBadge: { _ in "GPU · Metal" },
                timeout: 20
            )
        }
        let modelMenu = app.popUpButtons["测评模型"].firstMatch
        wait("Optimize model menu is ready", timeout: 20) { modelMenu.exists && modelMenu.isEnabled }
        if String(describing: modelMenu.value ?? "") != Self.smallModelOption {
            chooseMenuOption(menuLabel: "测评模型", exactItem: Self.smallModelOption, timeout: 20)
        }

        let autoSeg = waitForSegmentControl("自动调优", timeout: 10)
        let manualSeg = waitForSegmentControl("手动扫参", timeout: 10)
        wait("Auto-Tune segment is active by default for llama-cpp-fake", timeout: 10) {
            self.isControlSelected(autoSeg) && !self.isControlSelected(manualSeg)
        }

        _ = selectSegment("手动扫参", reveal: true, timeout: 10)
        expectText("对比参数", timeout: 10)
        expectText("批处理大小", timeout: 10)
        _ = selectSegment("自动调优", reveal: true, timeout: 10)

        expectText("llama.cpp 自动调优", timeout: 15)
        expectText("调优深度", timeout: 10)
        expectText("使用场景", timeout: 10)
        expectText("优化目标", timeout: 10)
        XCTAssertFalse(
            app.checkBoxes["允许轻微回答差异"].firstMatch.exists || textExists("允许轻微回答差异"),
            "llama.cpp Auto-Tune must not render Allow small differences option"
        )

        let startAutoTuneBtn = buttonMatching("开始 llama.cpp 自动调优")
        wait("llama.cpp Auto-Tune plan preview loads candidate items", timeout: 20) {
            if self.textExists("当前设备与模型无需额外的引擎级调优") || self.anyTextContains("无法检查 llama.cpp 调优项") {
                XCTFail("llama.cpp Auto-Tune plan unexpectedly reported unsupported or failed")
                return true
            }
            return self.descendantStartingWith("待测试 ").exists
                && self.anyTextContains("开启 Flash Attention")
                && startAutoTuneBtn.exists
                && startAutoTuneBtn.isEnabled
        }

        setToggleControl("允许量化调优", checked: true, timeout: 10)
        wait("Plan re-check includes lossy Q8_0 KV cache candidate", timeout: 15) {
            self.anyTextContains("KV 缓存量化 q8_0")
                && self.anyTextContains("· 有损")
                && startAutoTuneBtn.exists
                && startAutoTuneBtn.isEnabled
        }
        setToggleControl("允许量化调优", checked: false, timeout: 10)
        wait("Plan re-check restores lossless candidate set", timeout: 15) {
            !self.anyTextContains("KV 缓存量化 q8_0")
                && self.anyTextContains("开启 Flash Attention")
                && startAutoTuneBtn.exists
                && startAutoTuneBtn.isEnabled
        }

        setToggleControl("调优后自动运行正式测评", checked: false, timeout: 10)

        click("开始 llama.cpp 自动调优", timeout: 15)
        let stopAndStartBtn = buttonMatching("停止并开始")
        let savePresetBtn = buttonMatching("存为预设")
        let launchServiceBtn = buttonMatching("启动服务")
        var handledStopConfirm = false
        wait("llama.cpp Auto-Tune completes and renders Result card", timeout: 90) {
            if !handledStopConfirm && stopAndStartBtn.exists && stopAndStartBtn.isEnabled {
                self.revealIfNeeded(stopAndStartBtn)
                if !stopAndStartBtn.isHittable { self.dismissFloatingNotificationsIfPresent() }
                if stopAndStartBtn.isHittable {
                    self.waitForElementFrameToSettle(stopAndStartBtn)
                    stopAndStartBtn.click()
                    handledStopConfirm = true
                }
                return false
            }
            if self.anyTextContains("llama.cpp 自动调优失败")
                || self.textExists("llama.cpp 自动调优已取消。")
                || self.textExists("当前设备与模型不适用引擎自动调优。")
                || self.textExists("当前默认配置已是最快方案") {
                XCTFail("llama.cpp Auto-Tune did not produce a tuned speedup result")
                return true
            }
            return self.anyTextContains("提速 +")
                && self.textExists("无损一致")
                && savePresetBtn.exists
                && launchServiceBtn.exists
        }
        expectTextContaining("-fa=on", timeout: 10)
        expectExists(buttonMatching("运行正式测评"), timeout: 10)
        revealIfNeeded(launchServiceBtn)
        keepScreenshot("9b-Optimize-AutoTune-Result")

        waitForElementFrameToSettle(savePresetBtn)
        click("存为预设", timeout: 15)
        expectText("预设名称", timeout: 10)
        let savePresetSubmitBtn = buttonMatching("保存预设")
        expectExists(savePresetSubmitBtn, timeout: 10)
        waitForElementFrameToSettle(savePresetSubmitBtn)
        click("保存预设", timeout: 15)
        let overwriteBtn = buttonMatching("确认覆盖")
        var confirmedOverwrite = false
        var sawSavedToast = false
        wait("Save preset inline form closes cleanly after persisting preset", timeout: 15) {
            if self.anyTextContains("保存启动参数失败") {
                XCTFail("Saving Auto-Tune preset failed")
                return true
            }
            if !confirmedOverwrite && overwriteBtn.exists && overwriteBtn.isEnabled {
                self.revealIfNeeded(overwriteBtn)
                if !overwriteBtn.isHittable { self.dismissFloatingNotificationsIfPresent() }
                if overwriteBtn.isHittable {
                    self.waitForElementFrameToSettle(overwriteBtn)
                    overwriteBtn.click()
                    confirmedOverwrite = true
                }
                return false
            }
            if self.textExists("已保存启动参数") {
                sawSavedToast = true
            }
            return !savePresetSubmitBtn.exists && !overwriteBtn.exists
        }
        if !sawSavedToast {
            _ = poll(timeout: 2.0) { self.textExists("已保存启动参数") }
        }

        dismissFloatingNotificationsIfPresent()
        waitForElementFrameToSettle(launchServiceBtn)
        click("启动服务", timeout: 15)
        expectText("编辑启动参数", timeout: 15)
        expectText("llama.cpp 核心调优", timeout: 15)
        let editDrawer = app.dialogs["编辑启动参数"].firstMatch
        if editDrawer.exists {
            waitForElementFrameToSettle(editDrawer, timeout: 2.0)
        }
        RunLoop.current.run(until: Date().addingTimeInterval(0.35))
        wait("Service Params drawer hydrates Flash Attention enabled from Auto-Tune result", timeout: 15) {
            let drawer = self.app.dialogs["编辑启动参数"].firstMatch
            let scope: XCUIElement = drawer.exists ? drawer : self.app!
            let toggle = self.toggleControlElement("Flash Attention", in: scope)
            guard toggle.exists else { return false }
            self.revealIfNeeded(toggle)
            return self.isControlSelected(toggle)
        }
        keepScreenshot("9c-Services-AutoTune-Drawer-Hydrated")
        closeDrawer(closeLabel: "关闭编辑启动参数", markerText: "编辑启动参数")
        wait("Returns cleanly to Services page after closing drawer", timeout: 15) {
            self.textExists("受管服务") || self.textExists("暂无运行中的受管服务")
        }
    }

    // MARK: - Phase 4: Leaderboard, My Space, Feedback, Bell, Settings & App Update

    func verifyLeaderboardSpaceFeedbackSettingsAndUpdate() {
        verifyLeaderboardPage()
        verifyMySpacePage()
        verifyFeedbackAndNotifications()
        verifySettingsAndAppUpdate()
        captureWideWindowAndDarkVisualsIfScreenAllows()
    }

    private func verifyLeaderboardPage() {
        navigateSidebar("社区榜单", workspace: "模型测评工作区")
        selectTab("官方基线", timeout: 15)
        wait("Official baseline tab renders non-empty seeded rows and metrics", timeout: 15) {
            self.anyTextContains("条记录") && self.anyTextContains("tok/s") && !self.textExists("暂无实测记录")
        }

        selectTab("社区聚合", timeout: 15)
        wait("Community aggregates tab renders seeded aggregate row and metrics", timeout: 20) {
            self.anyTextContains("demo/small-q4-k-m")
                && self.anyTextContains("92.0%")
                && self.anyTextContains("86.4 tok/s")
                && !self.textExists("暂无实测记录")
        }

        selectTab("鹈鹕画廊", timeout: 15)
        clickFirstMatching(prefix: "查看大图：", timeout: 20)
        expectExists(buttonMatching("复制 SVG"), timeout: 15)
        click("复制 SVG", timeout: 10)
        dismissFloatingNotificationsIfPresent()
        sendKey(app, .escape)
        wait("Pelican lightbox closes", timeout: 10) { !self.buttonMatching("复制 SVG").exists }

        selectTab("社区实测", timeout: 15)
        click("筛选", timeout: 10)
        expectExists(buttonMatching("重置筛选"), timeout: 10)
        _ = selectSegment("思考开", reveal: true, timeout: 8)
        click("重置筛选", timeout: 10)
        wait("Leaderboard filter popover closes after reset", timeout: 10) {
            !self.buttonMatching("重置筛选").exists
        }

        let authorBtn = buttonMatching("@uitester")
        waitForHittableStable(authorBtn, description: "Submitter @uitester link appears in community submissions", requireEnabled: true, reveal: true, timeout: 20)
        authorBtn.click()
        expectExists(buttonMatching("返回社区榜单"), timeout: 15)
        keepScreenshot("10-Public-User-Profile")
        click("返回社区榜单", timeout: 15)
    }

    private func clickAlertConfirm(dialogTitle: String, confirmLabel: String, timeout: TimeInterval = 15) {
        expectText(dialogTitle, timeout: timeout)
        let pred = NSPredicate(format: "title == %@ OR label == %@", confirmLabel, confirmLabel)
        var target: XCUIElement?
        wait("Alert dialog \(dialogTitle) exposes confirm button \(confirmLabel)", timeout: timeout) {
            let scope = self.app.dialogs.allElementsBoundByIndex.last(where: { $0.exists && !$0.frame.isEmpty }) ?? self.app!
            let btn = scope.buttons.matching(pred).firstMatch
            guard btn.exists && btn.isEnabled else { return false }
            self.revealIfNeeded(btn)
            if !btn.isHittable { self.dismissFloatingNotificationsIfPresent() }
            if btn.isHittable { target = btn; return true }
            return false
        }
        guard let confirmBtn = target else { XCTFail("Missing confirm button \(confirmLabel) in \(dialogTitle)"); return }
        waitForElementFrameToSettle(confirmBtn)
        confirmBtn.click()
    }

    private func verifyMySpacePage() {
        dismissFloatingNotificationsIfPresent()
        clickFirstMatching(prefix: "@uitester · ", timeout: 15)
        expectExists(buttonMatching("编辑资料"), timeout: 20)

        click("编辑资料", timeout: 15)
        let nameField = waitForInputField(labeled: "显示名称", timeout: 15)
        let bioField = waitForInputField(labeled: "个人简介", timeout: 15)
        focusAndType(nameField, "UI Tester Updated", clearFirst: true)
        focusAndType(bioField, "Updated via FullSurfaceUITests.", clearFirst: true)
        click("保存", timeout: 15)
        wait("Profile edit saves against loopback stub", timeout: 20) {
            self.textExists("UI Tester Updated") && !self.buttonMatching("保存").exists
        }

        expectText("Seeded public submission", timeout: 15)
        click("撤回", timeout: 15)
        clickAlertConfirm(dialogTitle: "撤回这条实测？", confirmLabel: "撤回", timeout: 15)
        wait("Submission withdrawal succeeds and reveals permanent delete action", timeout: 20) {
            self.textExists("已撤回") && self.buttonMatching("永久删除").exists
        }
        dismissFloatingNotificationsIfPresent()
        click("永久删除", timeout: 15)
        clickAlertConfirm(dialogTitle: "永久删除已撤回记录？", confirmLabel: "永久删除", timeout: 15)
        wait("Withdrawn submission is permanently deleted while seeded approved row remains", timeout: 20) {
            !self.textExists("永久删除已撤回记录？")
                && !self.buttonMatching("永久删除").exists
                && self.textExists("Seeded public submission")
        }
        dismissFloatingNotificationsIfPresent()

        let fbTab = app.tabs.matching(NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "我的反馈", "我的反馈")).firstMatch
        let fbRadio = app.radioButtons.matching(NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "我的反馈", "我的反馈")).firstMatch
        wait("My Feedback tab exists", timeout: 15) { fbTab.exists || fbRadio.exists }
        let fbTarget = fbTab.exists ? fbTab : fbRadio
        waitForHittableStable(fbTarget, description: "My Feedback tab is hittable", requireEnabled: true, reveal: true, timeout: 10)
        fbTarget.click()
        expectText("Seeded UI feedback ticket", timeout: 15)
        expectText("Disposable seeded feedback ticket", timeout: 15)

        let previewBtn = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@ OR title BEGINSWITH %@", "预览截图", "预览截图")).firstMatch
        waitForHittableStable(previewBtn, description: "Feedback attachment preview button is hittable", requireEnabled: true, reveal: true, timeout: 15)
        previewBtn.click()
        let lightboxDialog = app.dialogs["sample.png"].firstMatch
        wait("Feedback screenshot lightbox opens with sample.png metadata", timeout: 15) {
            (lightboxDialog.exists || self.textExists("sample.png")) && self.anyTextContains("8 × 8")
        }
        keepScreenshot("11b-Feedback-Attachment-Lightbox")
        sendKey(app, .escape)
        wait("Feedback screenshot lightbox closes on Escape", timeout: 10) {
            !lightboxDialog.exists && !self.anyTextContains("8 × 8")
        }

        click("关闭工单", timeout: 15)
        wait("Disposable feedback ticket closes against loopback stub", timeout: 20) {
            self.textExists("已关闭")
        }
        dismissFloatingNotificationsIfPresent()
        click("删除", timeout: 15)
        clickAlertConfirm(dialogTitle: "永久删除这条反馈？", confirmLabel: "删除", timeout: 15)
        wait("Disposable feedback ticket is deleted while seeded attachment ticket remains", timeout: 20) {
            !self.textExists("永久删除这条反馈？")
                && !self.textExists("Disposable seeded feedback ticket")
                && self.textExists("Seeded UI feedback ticket")
        }
        dismissFloatingNotificationsIfPresent()
        keepScreenshot("11-My-Space")
    }

    private func verifyFeedbackAndNotifications() {
        dismissFloatingNotificationsIfPresent()
        click("意见反馈", timeout: 15)
        expectText("反馈问题", timeout: 15)

        focusAndType(waitForInputField(labeled: "标题", timeout: 15), "FullSurface UI automated feedback", clearFirst: true)
        focusAndType(waitForInputField(labeled: "详细说明", timeout: 15), "End-to-end feedback submission against loopback stub.", clearFirst: true)
        click("提交反馈", timeout: 15)
        wait("Feedback submission receipt renders ticket number", timeout: 25) {
            self.textExists("反馈已提交") || self.anyTextContains("反馈单 #")
        }
        keepScreenshot("12-Feedback-Receipt")
        click("关闭", timeout: 15)
        wait("Feedback dialog closes", timeout: 10) { !self.textExists("反馈已提交") }

        clickFirstMatching(prefix: "通知", timeout: 10)
        let inboxPanel = app.descendants(matching: .any).matching(
            NSPredicate(format: "label == %@ OR title == %@", "通知列表", "通知列表")
        ).firstMatch
        wait("Notification inbox popover opens", timeout: 10) {
            inboxPanel.exists && (self.buttonMatching("全部已读").exists || self.textExists("暂无未读通知。"))
        }
        Thread.sleep(forTimeInterval: 0.3)
        keepScreenshot("12b-Notifications-Inbox")
        sendKey(app, .escape)
        wait("Notification inbox popover closes on Escape", timeout: 10) {
            !inboxPanel.exists && !self.buttonMatching("全部已读").exists && !self.textExists("暂无未读通知。")
        }
    }

    private func verifySettingsAndAppUpdate() {
        navigateSidebar("设置")
        for tab in ["通用", "下载与网络", "桌面与后台", "工作区", "关于"] {
            expectTab(tab, timeout: 15)
        }

        let accentSwatch = app.radioButtons["深曜靛蓝"].firstMatch
        waitForHittableStable(accentSwatch, description: "Accent swatch 深曜靛蓝 is hittable", requireEnabled: true, reveal: true, timeout: 10)
        accentSwatch.click()
        wait("Accent swatch 深曜靛蓝 becomes selected", timeout: 5) { self.isControlSelected(accentSwatch) }
        _ = selectSegment("大", reveal: true, timeout: 10)
        _ = selectSegment("小", reveal: true, timeout: 10)

        selectTab("下载与网络", timeout: 15)
        _ = selectSegment("Hugging Face", reveal: true, timeout: 10)
        _ = selectSegment("ModelScope", reveal: true, timeout: 10)
        expectText("Hugging Face 镜像", timeout: 10)
        expectText("下载代理", timeout: 10)

        selectTab("桌面与后台", timeout: 15)
        let trayPred = NSPredicate(format: "title == %@ OR label == %@", "最小化到系统托盘", "最小化到系统托盘")
        let traySwitch = app.switches.matching(trayPred).firstMatch
        let trayBox = app.checkBoxes.matching(trayPred).firstMatch
        if poll(timeout: 8.0, condition: { (traySwitch.exists && traySwitch.isEnabled) || (trayBox.exists && trayBox.isEnabled) }) {
            toggleCheckbox("最小化到系统托盘", timeout: 8)
            toggleCheckbox("最小化到系统托盘", timeout: 8)
        }
        expectText("软件更新", timeout: 10)

        selectTab("工作区", timeout: 15)
        let wsField = waitForInputField(labeled: "工作区目录", timeout: 10)
        revealIfNeeded(wsField)
        wsField.click()
        sendKey(wsField, .rightArrow, modifierFlags: .command)
        typeLiteralText(wsField, "-dirty")
        click(buttonMatching("总览").exists ? "总览" : "测评报告", timeout: 15)
        expectExists(buttonMatching("放弃修改并离开"), timeout: 15)
        click("放弃修改并离开", timeout: 15)
        wait("Dirty settings leave dialog dismisses", timeout: 10) { !self.buttonMatching("放弃修改并离开").exists }
        navigateSidebar("设置")

        selectTab("关于", timeout: 15)
        expectText("关于 InferYard Studio", timeout: 10)

        selectTab("桌面与后台", timeout: 15)
        if !clickOptionalButton("查看更新", timeout: 5) && !clickOptionalButton("重启更新", timeout: 5) {
            click("检查更新", timeout: 15)
        }
        wait("App Update dialog reports loopback v9.9.9 update", timeout: 30) {
            self.anyTextContains("9.9.9")
                && (self.buttonMatching("立即更新").exists || self.buttonMatching("更新并重启").exists)
        }
        if buttonMatching("立即更新").exists && buttonMatching("立即更新").isEnabled {
            click("立即更新", timeout: 10)
        }
        // Verify download + SHA-256 verification reaches UpdateReadyToApply without clicking "更新并重启"
        // (applyPlatformUpdate on macOS runs hdiutil attach / replaces the .app bundle and quits the app).
        wait("App Update finishes download and SHA-256 verification for v9.9.9", timeout: 30) {
            self.anyTextContains("9.9.9")
                && self.buttonMatching("更新并重启").exists
                && self.buttonMatching("稍后").exists
        }
        keepScreenshot("13-App-Update-Dialog")
        click("稍后", timeout: 10)
        wait("App Update dialog closes cleanly after clicking Later", timeout: 10) {
            !self.buttonMatching("更新并重启").exists && !self.buttonMatching("稍后").exists
        }
    }

    // MARK: - Phase 5: Real Wide-Window (1740x950) & Dark Mode Visual Audit (5K/Wide Displays Only)

    private func resizeStudioWindowTo(width: CGFloat, height: CGFloat) -> Bool {
        let updatedW = resizeMainWindow(toWidth: width, tolerance: 40, maxAttempts: 4)
        return updatedW >= 1650
    }

    private func settleWideShot(_ name: String) {
        dismissFloatingNotificationsIfPresent()
        waitForElementFrameToSettle(contentScrollView, timeout: 1.5)
        RunLoop.current.run(until: Date().addingTimeInterval(0.45))
        keepScreenshot(name)
    }

    private func captureWideWindowAndDarkVisualsIfScreenAllows() {
        let hasWideScreen = NSScreen.screens.contains { $0.visibleFrame.width >= 1800 && $0.visibleFrame.height >= 960 }
        guard hasWideScreen else {
            return
        }
        // Reset font size to Default ("默认") and theme to Light ("浅色") before wide shots.
        selectTab("通用", timeout: 10)
        _ = selectSegment("默认", reveal: true, timeout: 8)
        _ = selectSegment("浅色", reveal: true, timeout: 8)

        guard resizeStudioWindowTo(width: 1740, height: 950) else { return }

        // 1. Wide Overview (7:5 asymmetric workbench)
        navigateSidebar("总览", workspace: "使用模型工作区")
        expectText("本地模型与引擎", timeout: 10)
        settleWideShot("W1-Overview-Wide-1740")

        // 2. Wide Services Empty (1120px dual-col hero + live memory) -> click 立即运行!
        navigateSidebar("服务与应用", workspace: "使用模型工作区")
        expectText("启动你的首个本地推理服务", timeout: 10)
        settleWideShot("W2-Services-Empty-Wide-1740")

        if clickOptionalButton("立即运行", timeout: 8) {
            waitForManagedServiceRunning(label: "fake llama-server", timeout: 60)
            settleWideShot("W3-Services-Running-Merged-Dock-Wide-1740")

            // 3. Wide Clients 7:5 Master-Detail
            let clientsTab = app.tabs.matching(NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "应用接入", "应用接入")).firstMatch
            let clientsRadio = app.radioButtons.matching(NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "应用接入", "应用接入")).firstMatch
            let clientsTarget = clientsTab.exists ? clientsTab : clientsRadio
            if clientsTarget.exists {
                clientsTarget.click()
                expectText("客户端详情", timeout: 10)
                settleWideShot("W4-Clients-MasterDetail-Wide-1740")
            }

            // 4. Wide Chat 3-Col
            let chatNav = buttonMatching("对话")
            if poll(timeout: 10.0, condition: { chatNav.exists && chatNav.isEnabled }) {
                chatNav.click()
                settleWideShot("W5-Chat-3Col-Wide-1740")
            }
        }

        // 5. Wide Models (Installed & Downloadable)
        navigateSidebar("模型", workspace: "使用模型工作区")
        selectTab("已安装", timeout: 10)
        settleWideShot("W6-Models-Installed-Wide-1740")
        selectTab("可下载", timeout: 10)
        settleWideShot("W6b-Models-Downloadable-Wide-1740")

        // 6. Wide Engines
        navigateSidebar("引擎", workspace: "使用模型工作区")
        settleWideShot("W7-Engines-Wide-1740")

        // 7. Wide Benchmarks Preflight & Real Suites
        navigateSidebar("测评任务", workspace: "模型测评工作区")
        selectTab("当前任务", timeout: 10)
        settleWideShot("W8-Benchmarks-Wide-1740")

        // 8. Wide Leaderboard + Hardware Anchor
        navigateSidebar("社区榜单", workspace: "模型测评工作区")
        settleWideShot("W9-Leaderboard-Wide-1740")

        // 9. Dark Theme Wide Shots (Settings, Overview, Services Merged Dock)
        navigateSidebar("设置")
        selectTab("通用", timeout: 10)
        _ = selectSegment("深色", reveal: true, timeout: 10)
        settleWideShot("W10-Dark-Settings-Wide-1740")

        navigateSidebar("总览", workspace: "使用模型工作区")
        settleWideShot("W11-Dark-Overview-Wide-1740")

        navigateSidebar("服务与应用", workspace: "使用模型工作区")
        selectTab("模型服务", timeout: 10)
        settleWideShot("W12-Dark-Services-Merged-Dock-Wide-1740")

        // Cleanly stop service & restore Light theme before tearDown.
        if buttonMatching("停止").exists {
            stopManagedService(label: "fake llama-server", timeout: 60)
        }
        navigateSidebar("设置")
        selectTab("通用", timeout: 10)
        _ = selectSegment("浅色", reveal: true, timeout: 8)
    }
}
