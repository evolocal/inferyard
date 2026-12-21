import XCTest

@MainActor
final class PairingExpiryRealUITests: StudioUITestCase {
    override var screenshotWindow: XCUIElement { app.windows["InferYard Studio"] }
    override var failureScreenshotName: String { "Failed pairing expiry window" }

    override func setUpWithError() throws {
        try launchStudioApp(
            appEnvKey: "INFERYARD_PAIRING_UI_APP",
            homeEnvKey: "INFERYARD_PAIRING_UI_HOME",
            skipReason: "Real pairing expiry UI E2E requires run_pairing_expiry.py",
            hostLockDirEnvKey: "INFERYARD_PAIRING_UI_HOST_LOCK_DIR",
            activate: false,
            windowTimeout: 20,
            exactWindowTitle: "InferYard Studio"
        )
    }

    func testRealPairingDialogIdleAcrossFiveMinuteExpiry() {
        let env = ProcessInfo.processInfo.environment
        let expiryTimeout = TimeInterval(env["INFERYARD_PAIRING_EXPIRY_TIMEOUT"] ?? "") ?? 340
        let minElapsedSeconds = TimeInterval(env["INFERYARD_PAIRING_MIN_ELAPSED"] ?? "") ?? 285

        let addButton = app.buttons["添加远端机器"].firstMatch
        expectExists(addButton, timeout: 15)
        wait("Add remote node button enabled", timeout: 10) { addButton.isEnabled }
        let dialogOpenStart = ProcessInfo.processInfo.systemUptime
        addButton.click()

        let waitingElem = app.staticTexts.matching(
            NSPredicate(format: "label BEGINSWITH %@", "正在等待新机器连入 · 配对码 ")
        ).firstMatch
        expectExists(waitingElem, timeout: 15)
        let initialWaitingLabel = waitingElem.label

        let cmdElem = app.staticTexts.matching(
            NSPredicate(format: "label BEGINSWITH %@", "inferyardd node join ")
        ).firstMatch
        expectExists(cmdElem, timeout: 10)

        let copyButton = app.buttons["复制配对命令"].firstMatch
        expectExists(copyButton, timeout: 10)
        XCTAssertTrue(copyButton.isEnabled, "Copy button must be enabled while pairing code is active")

        let countdownElem = app.staticTexts.matching(
            NSPredicate(format: "label MATCHES %@", "^0[0-5]:[0-5][0-9]$")
        ).firstMatch
        expectExists(countdownElem, timeout: 10)
        let initialCountdown = countdownElem.label
        keepScreenshot("01-pairing-active")

        wait("Pairing countdown must tick down autonomously on idle window", timeout: 10) {
            countdownElem.exists && countdownElem.label != initialCountdown
        }
        keepScreenshot("02-pairing-countdown-ticking")

        let expiredText = text("配对码已过期，请刷新后重试。")
        wait(
            "Pairing dialog must transition to expired state automatically without user interaction",
            timeout: expiryTimeout,
            pollInterval: 1.0
        ) {
            expiredText.exists
        }
        let elapsedSeconds = ProcessInfo.processInfo.systemUptime - dialogOpenStart
        XCTAssertGreaterThanOrEqual(
            elapsedSeconds,
            minElapsedSeconds,
            "Expected real ~5-minute TTL idle transition, got \(Int(elapsedSeconds))s"
        )
        wait("Copy button must disable after expiry", timeout: 5) { !copyButton.isEnabled }
        keepScreenshot("03-pairing-expired")

        let refreshButton = app.buttons["刷新配对码"].firstMatch
        expectExists(refreshButton, timeout: 10)
        refreshButton.click()

        wait("Refreshed pairing session must issue a new pairing code", timeout: 15) {
            waitingElem.exists && waitingElem.label != initialWaitingLabel
        }
        wait("Copy button must re-enable after refresh", timeout: 10) { copyButton.isEnabled }
        expectExists(countdownElem, timeout: 10)
        keepScreenshot("04-pairing-refreshed")

        _ = selectSegment("首次安装 / 跨网段", timeout: 10, maxSwitchLatency: 1.5)
        let curlCmd = app.staticTexts.matching(
            NSPredicate(format: "label BEGINSWITH %@", "curl -fsSL http://")
        ).firstMatch
        expectResponsive("Install mode curl command appears after clicking 首次安装 / 跨网段", maxLatency: 1.5) {
            curlCmd.exists
        }
        keepScreenshot("05-pairing-install-mode")

        let closeButton = app.buttons["关闭"].firstMatch
        if closeButton.exists { closeButton.click() }
    }
}
