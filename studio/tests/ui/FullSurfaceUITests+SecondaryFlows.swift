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
        navigateSidebar("测评", workspace: "测评工作区")
        selectTab("运行历史", timeout: 15)
        if let histSearch = optionalInputField(labeled: "搜索模型、题集或运行 ID…", timeout: 5) {
            focusAndType(histSearch, "hist-run-1", clearFirst: true)
            expectTextContaining("Demo-Small", timeout: 10)
        }
        let histRow = app.tableRows.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", "hist-run-1", "hist-run-1")).firstMatch
        if poll(timeout: 8.0, condition: { histRow.exists }) {
            revealIfNeeded(histRow)
            histRow.click()
            wait("History detail drawer opens", timeout: 10) {
                self.textExists("运行目录") || self.textExists("独立运行")
            }
            closeDrawer(closeLabel: "关闭", markerText: "运行目录")
        }
        _ = clickOptionalButton("清空筛选", timeout: 3)

        selectTab("当前任务", timeout: 15)
        openBenchmarkSetup(engineReadyTimeout: 30)
        chooseMenuPrefixOption(
            menuLabel: "引擎",
            prefix: Self.fakeEngineName,
            expectedBackendBadge: { _ in "GPU · Metal" },
            timeout: 20
        )

        selectTab("长上下文速度", timeout: 15)
        chooseMenuOption(menuLabel: "测评模型", exactItem: Self.longCtxModelOption, timeout: 20)
        for tier in ["64K", "128K", "256K"] {
            _ = selectSegment(tier, reveal: true, timeout: 10)
        }

        selectTab("最佳配置", timeout: 15)
        _ = selectSegment("调参数", reveal: true, timeout: 10)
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
        navigateSidebar("报告", workspace: "测评工作区")

        selectTab("长上下文速度", timeout: 15)
        let speedRow = app.tableRows.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", "speed-demo-1", "speed-demo-1")).firstMatch
        if poll(timeout: 10.0, condition: { speedRow.exists }) {
            revealIfNeeded(speedRow)
            speedRow.click()
            click("打开长上下文速度结果", timeout: 15)
            expectExists(buttonMatching("返回历史任务"), timeout: 15)
            click("返回历史任务", timeout: 15)
        }

        selectTab("最佳配置", timeout: 15)
        let sweepBtn = app.buttons.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", Self.smallModelName, Self.smallModelName)).firstMatch
        if poll(timeout: 10.0, condition: { sweepBtn.exists }) {
            revealIfNeeded(sweepBtn)
            sweepBtn.click()
            expectExists(buttonMatching("返回最佳配置批次"), timeout: 15)
            click("返回最佳配置批次", timeout: 15)
        }

        selectTab("测评报告", timeout: 15)
        verifyCreateReportFromHistoryDiscard()
        verifyReportDetailCommunityPushAndShareCard()
        verifyReportCompare()
    }

    private func verifyCreateReportFromHistoryDiscard() {
        guard clickOptionalButton("从历史运行生成报告", timeout: 10) else { return }
        var targetCheck: XCUIElement?
        if poll(timeout: 8.0, condition: {
            let scope = self.app.dialogs.allElementsBoundByIndex.last(where: { $0.exists && !$0.frame.isEmpty }) ?? self.app!
            let cb = scope.checkBoxes.firstMatch
            if cb.exists && cb.isEnabled { targetCheck = cb; return true }
            return false
        }), let anyCheck = targetCheck {
            revealIfNeeded(anyCheck)
            anyCheck.click()
            if !clickOptionalButton("关闭", timeout: 5) && !clickOptionalButton("取消", timeout: 3) {
                app.typeKey(.escape, modifierFlags: [])
            }
            if clickOptionalButton("放弃选择", timeout: 8) {
                wait("Create-report drawer dismissed after discard confirm", timeout: 10) {
                    !self.buttonMatching("放弃选择").exists && !anyCheck.exists
                }
            }
        } else {
            app.typeKey(.escape, modifierFlags: [])
        }
    }

    private func verifyReportDetailCommunityPushAndShareCard() {
        let repSearch = optionalInputField(labeled: "搜索模型、引擎、题集或报告 ID…", timeout: 5)
        if let repSearch {
            focusAndType(repSearch, "rep-alpha", clearFirst: true)
        }
        let repBtn = app.buttons.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", Self.smallModelName, Self.smallModelName)).firstMatch
        wait("Seeded rep-alpha report row exists and is hittable", timeout: 15) {
            guard repBtn.exists && repBtn.isEnabled else { return false }
            self.revealIfNeeded(repBtn)
            if !repBtn.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return repBtn.isHittable
        }
        repBtn.click()
        expectText("各类任务表现", timeout: 20)
        expectText("逐题结果", timeout: 15)

        for seg in ["通过", "未通过", "无法评分", "全部"] {
            _ = selectSegment(seg, reveal: true, timeout: 8)
        }

        let caseRow = app.tableRows.matching(NSPredicate(format: "label CONTAINS %@ OR title CONTAINS %@", "inst-01", "inst-01")).firstMatch
        if poll(timeout: 8.0, condition: { caseRow.exists }) {
            revealIfNeeded(caseRow)
            caseRow.click()
            _ = poll(timeout: 5.0) { self.anyTextContains("请用两句话总结") || self.anyTextContains("本地推理可保护隐私") }
            app.typeKey(.escape, modifierFlags: [])
            _ = poll(timeout: 5.0) { self.app.dialogs.allElementsBoundByIndex.filter({ $0.exists && !$0.frame.isEmpty }).isEmpty }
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
        if app.checkBoxes["隐藏硬件信息"].firstMatch.exists {
            toggleCheckbox("隐藏硬件信息", timeout: 8)
            toggleCheckbox("隐藏硬件信息", timeout: 8)
        }
        wait("Share card preview finishes rendering", timeout: 20) {
            let zoomBtn = self.buttonMatching("放大预览")
            return zoomBtn.exists && zoomBtn.isEnabled
        }
        click("放大预览", timeout: 10)
        expectExists(buttonMatching("返回设置"), timeout: 10)
        app.typeKey(.escape, modifierFlags: [])
        expectExists(buttonMatching("放大预览"), timeout: 10)
        app.typeKey(.escape, modifierFlags: [])
        wait("Share card dialog closes on second Escape", timeout: 10) { !self.buttonMatching("放大预览").exists }

        click("返回报告列表", timeout: 15)
        if !clickOptionalButton("清空筛选", timeout: 3),
           let repSearch = optionalInputField(labeled: "搜索模型、引擎、题集或报告 ID…", timeout: 3) {
            focusAndType(repSearch, "", clearFirst: true)
        }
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

    // MARK: - Phase 4: Leaderboard, My Space, Feedback, Bell, Settings & App Update

    func verifyLeaderboardSpaceFeedbackSettingsAndUpdate() {
        verifyLeaderboardPage()
        verifyMySpacePage()
        verifyFeedbackAndNotifications()
        verifySettingsAndAppUpdate()
    }

    private func verifyLeaderboardPage() {
        navigateSidebar("社区榜单", workspace: "测评工作区")
        for tab in ["官方基线", "社区聚合", "Pelican 画廊"] {
            selectTab(tab, timeout: 15)
        }

        clickFirstMatching(prefix: "查看大图：", timeout: 20)
        expectExists(buttonMatching("复制 SVG"), timeout: 15)
        click("复制 SVG", timeout: 10)
        if !clickOptionalButton("关闭", timeout: 5) {
            app.typeKey(.escape, modifierFlags: [])
        }
        wait("Pelican lightbox closes", timeout: 10) { !self.buttonMatching("复制 SVG").exists }

        selectTab("社区实测", timeout: 15)
        if clickOptionalButton("筛选", timeout: 8) {
            expectExists(buttonMatching("重置筛选"), timeout: 10)
            _ = selectSegment("思考开", reveal: true, timeout: 8)
            click("重置筛选", timeout: 10)
        }

        let authorBtn = buttonMatching("@uitester")
        wait("Submitter @uitester link appears in community submissions", timeout: 20) {
            guard authorBtn.exists && authorBtn.isEnabled else { return false }
            self.revealIfNeeded(authorBtn)
            if !authorBtn.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return authorBtn.isHittable
        }
        authorBtn.click()
        expectExists(buttonMatching("返回社区榜单"), timeout: 15)
        keepScreenshot("10-Public-User-Profile")
        click("返回社区榜单", timeout: 15)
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

        let fbTab = app.tabs.matching(NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "我的反馈", "我的反馈")).firstMatch
        let fbRadio = app.radioButtons.matching(NSPredicate(format: "title BEGINSWITH %@ OR label BEGINSWITH %@", "我的反馈", "我的反馈")).firstMatch
        wait("My Feedback tab exists", timeout: 15) { fbTab.exists || fbRadio.exists }
        let fbTarget = fbTab.exists ? fbTab : fbRadio
        revealIfNeeded(fbTarget)
        fbTarget.click()
        expectText("Seeded UI feedback ticket", timeout: 15)

        let previewBtn = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@ OR title BEGINSWITH %@", "预览截图", "预览截图")).firstMatch
        if poll(timeout: 15.0, condition: {
            guard previewBtn.exists && previewBtn.isEnabled else { return false }
            self.revealIfNeeded(previewBtn)
            if !previewBtn.isHittable { self.dismissFloatingNotificationsIfPresent() }
            return previewBtn.isHittable
        }) {
            previewBtn.click()
            _ = poll(timeout: 5.0) { self.textExists("sample.png") }
            app.typeKey(.escape, modifierFlags: [])
        }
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
        _ = poll(timeout: 3.0) { self.textExists("通知") }
        app.typeKey(.escape, modifierFlags: [])
    }

    private func verifySettingsAndAppUpdate() {
        navigateSidebar("设置")
        expectTab("通用", timeout: 15)

        let accentSwatch = app.radioButtons["深曜靛蓝"].firstMatch
        if poll(timeout: 10.0, condition: { accentSwatch.exists }) {
            revealIfNeeded(accentSwatch)
            accentSwatch.click()
        }
        _ = selectSegment("大", reveal: true, timeout: 10)
        _ = selectSegment("小", reveal: true, timeout: 10)
        _ = selectSegment("Hugging Face", reveal: true, timeout: 10)
        _ = selectSegment("ModelScope", reveal: true, timeout: 10)

        let trayPred = NSPredicate(format: "title == %@ OR label == %@", "最小化到系统托盘", "最小化到系统托盘")
        let traySwitch = app.switches.matching(trayPred).firstMatch
        let trayBox = app.checkBoxes.matching(trayPred).firstMatch
        if poll(timeout: 8.0, condition: { (traySwitch.exists && traySwitch.isEnabled) || (trayBox.exists && trayBox.isEnabled) }) {
            toggleCheckbox("最小化到系统托盘", timeout: 8)
            toggleCheckbox("最小化到系统托盘", timeout: 8)
        }

        if let wsField = optionalInputField(labeled: "工作区目录", timeout: 10) {
            revealIfNeeded(wsField)
            wsField.click()
            wsField.typeKey(.rightArrow, modifierFlags: .command)
            typeLiteralText(wsField, "-dirty")
            click(buttonMatching("总览").exists ? "总览" : "报告", timeout: 15)
            expectExists(buttonMatching("放弃修改并离开"), timeout: 15)
            click("放弃修改并离开", timeout: 15)
            wait("Dirty settings leave dialog dismisses", timeout: 10) { !self.buttonMatching("放弃修改并离开").exists }
            navigateSidebar("设置")
        }

        if !clickOptionalButton("查看更新", timeout: 5) && !clickOptionalButton("重启更新", timeout: 5) {
            click("检查更新", timeout: 15)
        }
        wait("App Update dialog reports loopback v9.9.9 update", timeout: 30) {
            self.anyTextContains("9.9.9") || self.buttonMatching("更新并重启").exists || self.anyTextContains("发现新版本")
        }
        keepScreenshot("13-App-Update-Dialog")
        if !clickOptionalButton("稍后", timeout: 5) {
            if !clickOptionalButton("关闭", timeout: 5) {
                app.typeKey(.escape, modifierFlags: [])
            }
        }
    }
}
