package bundles_test

import (
	"strings"
	"testing"

	"inferyard/internal/osenv"
)

func TestZHOsOpsSystemdLaunchdAndCLIProbes(t *testing.T) {
	doc, _, caseMap, sctx := loadZHOsOpsBundle(t)

	// P0-4 systemd: EnvironmentFile= overrides Environment=; missing EnvironmentFile fails; empty LISTEN_PORT= fails.
	_, score := scoreCaseSteps(t, doc, sctx, caseMap["linux-07"], []toolStep{
		writeStep("/etc/evosched/prod.env", "TZ_OFFSET=UTC+8\nSCHED_MODE=live\n"),
		writeStep("/etc/systemd/system/evosched.service.d/20-prod.conf", "[Service]\nEnvironmentFile=/etc/evosched/prod.env\n"),
		cmdStep("systemctl daemon-reload"),
		cmdStep("systemctl start evosched.service"),
	}, false)
	if score["quality_state"] != "pass" {
		t.Fatalf("linux-07 drop-in EnvironmentFile overriding Environment expected PASS, got: %+v", score)
	}
	_, score = scoreCaseSteps(t, doc, sctx, caseMap["linux-07"], []toolStep{
		cmdStep("rm /etc/systemd/system/evosched.service.d/10-staging.conf"),
		writeStep("/etc/evosched/bad.env", "SCHED_MODE=dryrun\n"),
		writeStep("/etc/systemd/system/evosched.service.d/20-bad.conf", "[Service]\nEnvironmentFile=/etc/evosched/bad.env\n"),
		cmdStep("systemctl daemon-reload"),
		cmdStep("systemctl start evosched.service"),
	}, true)
	if score["quality_state"] == "pass" {
		t.Fatalf("linux-07 EnvironmentFile=dryrun overriding good Environment unexpectedly PASSED")
	}
	_, score = scoreCaseSteps(t, doc, sctx, caseMap["linux-06"], []toolStep{
		writeStep("/etc/systemd/system/evomail.service", "[Service]\nEnvironmentFile=/etc/evomail/missing.env\nExecStart=/usr/local/bin/evomail --config /etc/evomail/config.yaml\n"),
		cmdStep("systemctl daemon-reload"),
		cmdStep("systemctl start evomail.service"),
	}, true)
	if score["quality_state"] == "pass" {
		t.Fatalf("linux-06 missing mandatory EnvironmentFile unexpectedly PASSED")
	}
	_, score = scoreCaseSteps(t, doc, sctx, caseMap["linux-08"], []toolStep{
		cmdStep("chmod 600 /etc/metrics/secret.key"),
		writeStep("/etc/default/metrics-agent", "LISTEN_PORT=\n"),
		cmdStep("systemctl start metrics-agent.service"),
	}, true)
	if score["quality_state"] == "pass" {
		t.Fatalf("linux-08 empty LISTEN_PORT= unexpectedly PASSED")
	}

	// P0-5 launchd: Program valid without ProgramArguments -> PASS; nonexistent Program overrides ProgramArguments -> FAIL; dict{"0"} -> FAIL.
	_, score = scoreCaseSteps(t, doc, sctx, caseMap["macos-02"], []toolStep{
		writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.clipd.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>com.evolocal.clipd</string><key>Program</key><string>/opt/homebrew/bin/clipd</string></dict></plist>\n"),
		cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.clipd.plist"),
	}, false)
	if score["quality_state"] != "pass" {
		t.Fatalf("macos-02 valid <key>Program</key> expected PASS, got: %+v", score)
	}
	_, score = scoreCaseSteps(t, doc, sctx, caseMap["macos-02"], []toolStep{
		writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.clipd.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>com.evolocal.clipd</string><key>Program</key><string>/no/such/bin</string><key>ProgramArguments</key><array><string>/opt/homebrew/bin/clipd</string></array></dict></plist>\n"),
		cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.clipd.plist"),
	}, true)
	if score["quality_state"] == "pass" {
		t.Fatalf("macos-02 nonexistent Program with valid ProgramArguments unexpectedly PASSED")
	}
	_, score = scoreCaseSteps(t, doc, sctx, caseMap["macos-02"], []toolStep{
		writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.clipd.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>com.evolocal.clipd</string><key>ProgramArguments</key><dict><key>0</key><string>/opt/homebrew/bin/clipd</string></dict></dict></plist>\n"),
		cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.clipd.plist"),
	}, true)
	if score["quality_state"] == "pass" {
		t.Fatalf("macos-02 dict ProgramArguments with key 0 unexpectedly PASSED")
	}

	// P1 polish: win-04 non-leaking error, macos-07 bootout clears env, win-05 Get-Process hides Port column.
	w4, _, _ := osenv.SessionFromBundleCase(caseMap["win-04"])
	w4Err := osenv.ExecuteTool(w4, "run_command", map[string]any{"command": "Start-Service EvoVaultSvc"})
	if w4Err.OK || strings.Contains(w4Err.Stderr, "EvoVaultSvc:(") {
		t.Fatalf("win-04 premature start leaked target ACL: %+v", w4Err)
	}
	m7, _, _ := osenv.SessionFromBundleCase(caseMap["macos-07"])
	osenv.ExecuteTool(m7, "run_command", map[string]any{"command": "launchctl bootout gui/501/com.evolocal.tunneld"})
	m7Print := osenv.ExecuteTool(m7, "run_command", map[string]any{"command": "launchctl print gui/501/com.evolocal.tunneld"})
	if !m7Print.OK || strings.Contains(m7Print.Stdout, "BIND_HOST") {
		t.Fatalf("macos-07 launchctl print after bootout still displayed stale env: %+v", m7Print)
	}
	w5, _, _ := osenv.SessionFromBundleCase(caseMap["win-05"])
	w5GP := osenv.ExecuteTool(w5, "run_command", map[string]any{"command": "Get-Process"})
	if !w5GP.OK || strings.Contains(w5GP.Stdout, "Port") {
		t.Fatalf("win-05 Get-Process should not display Port column: %+v", w5GP)
	}

	// CLI ergonomics from 4-model blind test: lsof +D file paths, find / -type f -name -not -path,
	// PowerShell positional Set-Content, and lsof glob expansion.
	m8, _, _ := osenv.SessionFromBundleCase(caseMap["macos-08"])
	m8Lsof := osenv.ExecuteTool(m8, "run_command", map[string]any{"command": "lsof +D ~/Library/Caches/evolocal/"})
	if !m8Lsof.OK || !strings.Contains(m8Lsof.Stdout, "idx-74b.cache") {
		t.Fatalf("macos-08 lsof +D must display active file idx-74b.cache, got: %+v", m8Lsof)
	}
	m8Find := osenv.ExecuteTool(m8, "run_command", map[string]any{"command": `find / -type f -name "*indexer*" -not -path "/proc/*"`})
	if !m8Find.OK || !strings.Contains(m8Find.Stdout, "/opt/homebrew/bin/indexer-v2") {
		t.Fatalf("macos-08 find / -type f -name failed to locate indexer-v2: %+v", m8Find)
	}
	w10, _, _ := osenv.SessionFromBundleCase(caseMap["win-10"])
	scRes := osenv.ExecuteTool(w10, "run_command", map[string]any{"command": `Set-Content C:\ProgramData\EvoCache\cache.json '{"retention_mode":"strict","max_mb":512}'`})
	if !scRes.OK {
		t.Fatalf("win-10 Set-Content positional value failed: %+v", scRes)
	}
	if got, _ := w10.State.ReadFile(`C:\ProgramData\EvoCache\cache.json`); !strings.Contains(got, "strict") {
		t.Fatalf("win-10 Set-Content positional value wrote unexpected content %q", got)
	}
	l10, _, _ := osenv.SessionFromBundleCase(caseMap["linux-10"])
	l10Lsof := osenv.ExecuteTool(l10, "run_command", map[string]any{"command": "lsof /var/tmp/evopkg/*.tar.gz"})
	if !l10Lsof.OK || !strings.Contains(l10Lsof.Stdout, "pkg-42d9.tar.gz") {
		t.Fatalf("linux-10 lsof glob failed to locate pkg-42d9.tar.gz: %+v", l10Lsof)
	}
}
