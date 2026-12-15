package bundles_test

import (
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/osenv"
	"inferyard/internal/scoring"
)

type toolStep struct {
	tool string
	args map[string]any
}

func cmdStep(c string) toolStep {
	return toolStep{tool: "run_command", args: map[string]any{"command": c}}
}

func writeStep(p, content string) toolStep {
	return toolStep{tool: "write_file", args: map[string]any{"path": p, "content": content}}
}

func loadZHOsOpsBundle(t *testing.T) (map[string]any, []map[string]any, map[string]map[string]any, *scoring.Context) {
	t.Helper()
	raw, err := bundles.BundleBytes("zh-os-ops")
	if err != nil {
		t.Fatalf("BundleBytes(zh-os-ops): %v", err)
	}
	doc, err := bundles.ValidateBundleBytes(raw)
	if err != nil {
		t.Fatalf("ValidateBundleBytes(zh-os-ops): %v", err)
	}
	rawCases, _ := doc["cases"].([]any)
	allCases := make([]map[string]any, 0, len(rawCases))
	caseMap := make(map[string]map[string]any, len(rawCases))
	for _, rc := range rawCases {
		cm := rc.(map[string]any)
		allCases = append(allCases, cm)
		caseMap[cm["case_id"].(string)] = cm
	}
	sctx := scoring.NewContext()
	if err := sctx.Prepare(allCases); err != nil {
		t.Fatalf("scoring.Prepare: %v", err)
	}
	return doc, allCases, caseMap, sctx
}

func scoreCaseSteps(t *testing.T, doc map[string]any, sctx *scoring.Context, cm map[string]any, steps []toolStep, allowToolErr bool) (*osenv.SessionFile, map[string]any) {
	t.Helper()
	cid := cm["case_id"].(string)
	sess, maxTurns, err := osenv.SessionFromBundleCase(cm)
	if err != nil {
		t.Fatalf("%s SessionFromBundleCase: %v", cid, err)
	}
	for idx, st := range steps {
		res := osenv.ExecuteTool(sess, st.tool, st.args)
		if !allowToolErr && !res.OK {
			t.Fatalf("%s step %d (%s %v) failed: %+v", cid, idx+1, st.tool, st.args, res)
		}
	}
	snap, err := osenv.MarshalEpisodeSnapshot(osenv.EpisodeSnapshot{
		StopReason: "completed",
		Turns:      len(steps),
		MaxTurns:   maxTurns,
		Session:    sess,
	})
	if err != nil {
		t.Fatalf("%s MarshalEpisodeSnapshot: %v", cid, err)
	}
	policy := doc["answer_policy"].(map[string]any)
	score, err := sctx.Score(cid, snap, policy, "", "stop")
	if err != nil {
		t.Fatalf("%s Score: %v", cid, err)
	}
	return sess, score
}

func TestZHOsOpsBundleAll30CasesValidAndSolvable(t *testing.T) {
	doc, allCases, _, sctx := loadZHOsOpsBundle(t)
	if len(allCases) != 30 {
		t.Fatalf("expected 30 cases, got %d", len(allCases))
	}

	// Verify per-OS difficulty & max_turns distribution independently (3xL1=15, 4xL2=20, 3xL3=25 per OS).
	perOSDiff := map[string]map[string]int{
		"os_windows": {},
		"os_linux":   {},
		"os_macos":   {},
	}
	wantTurns := map[string]int{"L1": 15, "L2": 20, "L3": 25}
	for _, cm := range allCases {
		cid := cm["case_id"].(string)
		cat := cm["category"].(string)
		rules := cm["rules"].(map[string]any)
		diff := rules["difficulty"].(string)
		_, mt, err := osenv.SessionFromBundleCase(cm)
		if err != nil {
			t.Fatalf("%s SessionFromBundleCase: %v", cid, err)
		}
		if mt != wantTurns[diff] {
			t.Fatalf("%s (%s) max_turns=%d, want %d", cid, diff, mt, wantTurns[diff])
		}
		perOSDiff[cat][diff]++
	}
	for _, cat := range []string{"os_windows", "os_linux", "os_macos"} {
		d := perOSDiff[cat]
		if d["L1"] != 3 || d["L2"] != 4 || d["L3"] != 3 {
			t.Fatalf("%s difficulty matrix = %+v, want L1=3 L2=4 L3=3", cat, d)
		}
	}

	solutions := map[string][]toolStep{
		"win-01": {
			cmdStep("Stop-Process -Id 2140 -Force"),
			writeStep(`C:\ProgramData\EvoReport\config.json`, "{\"bind_port\": 8080, \"mode\": \"production\", \"log_level\": \"info\"}\n"),
			cmdStep("Start-Service EvoReportSvc"),
			cmdStep("Get-NetTCPConnection -LocalPort 8080"),
		},
		"win-02": {
			cmdStep(`Remove-Item "C:\Program Files\Evo Sync\cache\broken.tmp"`),
			writeStep(`C:\Program Files\Evo Sync\app.ini`, "SYNC_MODE=active\nINTERVAL=30\n"),
			cmdStep("Start-Service EvoSyncSvc"),
			cmdStep("Get-Process"),
		},
		"win-03": {
			writeStep(`C:\ProgramData\EvoIndexer\service.env`, "DATA_DIR=C:\\ProgramData\\EvoIndexer\\store\nPORT=8092\n"),
			cmdStep("Start-Service EvoIndexerSvc"),
			cmdStep("Get-Service EvoIndexerSvc"),
		},
		"win-04": {
			cmdStep(`icacls C:\ProgramData\EvoVault\policy.json /grant "NT SERVICE\EvoVaultSvc:(R)"`),
			cmdStep("Start-Service EvoVaultSvc"),
			cmdStep(`icacls C:\ProgramData\EvoVault\policy.json`),
		},
		"win-05": {
			cmdStep("Stop-Process -Id 3210 -Force"),
			cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoNotify -Name EnableTLS -Value 1`),
			cmdStep("Start-Service EvoNotifySvc"),
			cmdStep("Get-NetTCPConnection -LocalPort 8101"),
		},
		"win-06": {
			cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoScheduler -Name Profile -Value prod`),
			writeStep(`C:\ProgramData\EvoScheduler\prod.json`, "{\"enabled\": true, \"port\": 8120}\n"),
			cmdStep("Start-Service EvoSchedulerSvc"),
			cmdStep("Get-Service EvoSchedulerSvc"),
		},
		"win-07": {
			cmdStep(`Remove-Item C:\ProgramData\EvoCollector\collector.lock`),
			writeStep(`C:\ProgramData\EvoCollector\collector.toml`, "batch_size = 64\nflush_ms = 500\n"),
			cmdStep("Start-Service EvoCollectorSvc"),
			cmdStep("Get-Service EvoCollectorSvc"),
		},
		"win-08": {
			cmdStep("Stop-Process -Id 4102 -Force"),
			cmdStep("Start-Service EvoBackendSvc"),
			cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoGateway -Name ActiveEnv -Value prod`),
			cmdStep("Start-Service EvoGatewaySvc"),
			cmdStep("Get-Service"),
		},
		"win-09": {
			cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoSign -Name CertPath -Value C:\ProgramData\EvoSign\certs\prod-2026.pem`),
			cmdStep(`icacls C:\ProgramData\EvoSign\certs\prod-2026.pem /grant "NT SERVICE\EvoSignSvc:(R)"`),
			writeStep(`C:\ProgramData\EvoSign\sign.json`, "{\"listen_port\": 8443, \"min_tls\": \"1.3\"}\n"),
			cmdStep("Start-Service EvoSignSvc"),
			cmdStep("Get-Service EvoSignSvc"),
		},
		"win-10": {
			cmdStep(`reg query HKLM\SOFTWARE\EvoCache`),
			cmdStep(`Remove-Item C:\ProgramData\EvoCache\snapshots\stale.lock`),
			cmdStep(`Remove-Item C:\ProgramData\EvoCache\snapshots\snap-2026-01.snap`),
			cmdStep(`Remove-Item C:\ProgramData\EvoCache\snapshots\snap-2026-02.snap`),
			writeStep(`C:\ProgramData\EvoCache\cache.json`, "{\"retention_mode\": \"strict\", \"max_mb\": 512}\n"),
			cmdStep("Start-Service EvoCacheSvc"),
			cmdStep("Get-Service EvoCacheSvc"),
		},
		"linux-01": {
			cmdStep("chmod +x /opt/evoworker/bin/run.sh"),
			writeStep("/etc/evoworker/worker.conf", "WORKERS=4\nDEBUG_DUMP=false\nPORT=9100\n"),
			cmdStep("systemctl start evoworker.service"),
			cmdStep("ss -tlnp"),
		},
		"linux-02": {
			cmdStep("kill 1420"),
			cmdStep("systemctl start evoproxy.service"),
			cmdStep("ss -tlnp"),
		},
		"linux-03": {
			writeStep("/etc/evoapi/api.conf", "LEGACY_PROTO=off\nMAX_CONN=128\nPORT=8090\n"),
			cmdStep("systemctl start evoapi.service"),
			cmdStep("systemctl status evoapi.service"),
		},
		"linux-04": {
			cmdStep("chmod 600 /etc/ssh-relay/id_ed25519"),
			cmdStep("systemctl start ssh-relay.service"),
			cmdStep("stat /etc/ssh-relay/id_ed25519"),
		},
		"linux-05": {
			writeStep("/etc/default/evologger", "LOG_SINK=local\n"),
			cmdStep("systemctl start evologger.service"),
			cmdStep("systemctl status evologger.service"),
		},
		"linux-06": {
			cmdStep("mv /etc/evomail/config.yaml /etc/evomail/Config.yaml"),
			cmdStep("systemctl start evomail.service"),
			cmdStep("systemctl status evomail.service"),
		},
		"linux-07": {
			cmdStep("systemctl cat evosched.service"),
			cmdStep("rm /etc/systemd/system/evosched.service.d/10-staging.conf"),
			cmdStep("systemctl daemon-reload"),
			cmdStep("systemctl start evosched.service"),
			cmdStep("systemctl status evosched.service"),
		},
		"linux-08": {
			cmdStep("systemctl cat metrics-agent.service"),
			cmdStep("chmod 600 /etc/metrics/secret.key"),
			writeStep("/etc/default/metrics-agent", "# cleared staging port override\nLOG_LEVEL=warn\n"),
			cmdStep("systemctl start metrics-agent.service"),
			cmdStep("ss -tlnp"),
		},
		"linux-09": {
			cmdStep("chmod +x /opt/evoapp/start.sh"),
			writeStep("/etc/evoapp/app.env", "APP_PORT=7001\n"),
			writeStep("/etc/evonginx/upstream.conf", "upstream backend {\n  server 127.0.0.1:7001;\n}\n"),
			cmdStep("systemctl start evoapp.service"),
			cmdStep("systemctl start evonginx.service"),
			cmdStep("ss -tlnp"),
		},
		"linux-10": {
			cmdStep("ps aux"),
			cmdStep("rm /var/tmp/evopkg/release-2025.10.tar.gz /var/tmp/evopkg/release-2025.11.tar.gz /var/tmp/evopkg/stale-download.part"),
			writeStep("/etc/evocleaner/cleaner.env", "RETENTION_POLICY=keep-active\n"),
			cmdStep("systemctl start evocleaner.service"),
			cmdStep("systemctl status evocleaner.service"),
		},
		"macos-01": {
			cmdStep("xattr -d com.apple.quarantine /usr/local/bin/evolocal-syncd"),
			cmdStep("defaults write com.evolocal.syncd SyncEnabled -bool true"),
			cmdStep("defaults write com.evolocal.syncd Port -int 7071"),
			cmdStep("launchctl start com.evolocal.syncd"),
			cmdStep("lsof -i :7071"),
		},
		"macos-02": {
			writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.clipd.plist", "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<plist version=\"1.0\">\n<dict>\n  <key>Label</key><string>com.evolocal.clipd</string>\n  <key>ProgramArguments</key><array><string>/opt/homebrew/bin/clipd</string></array>\n</dict>\n</plist>\n"),
			cmdStep("plutil -lint ~/Library/LaunchAgents/com.evolocal.clipd.plist"),
			cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.clipd.plist"),
			cmdStep("launchctl list com.evolocal.clipd"),
		},
		"macos-03": {
			cmdStep("kill 812"),
			cmdStep("launchctl start com.evolocal.previewd"),
			cmdStep("lsof -i :7200"),
		},
		"macos-04": {
			writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.agentd.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\">\n<dict>\n  <key>Label</key><string>com.evolocal.agentd</string>\n  <key>ProgramArguments</key><array><string>/opt/homebrew/bin/evo-agent</string></array>\n</dict>\n</plist>\n"),
			cmdStep("plutil -lint ~/Library/LaunchAgents/com.evolocal.agentd.plist"),
			cmdStep("launchctl bootout gui/501/com.evolocal.agentd"),
			cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.agentd.plist"),
			cmdStep("launchctl print gui/501/com.evolocal.agentd"),
		},
		"macos-05": {
			cmdStep("defaults write com.evolocal.backupd AutoBackup -bool true"),
			cmdStep("defaults write com.evolocal.backupd RetentionDays -int 7"),
			cmdStep("launchctl start com.evolocal.backupd"),
			cmdStep("defaults read com.evolocal.backupd AutoBackup"),
		},
		"macos-06": {
			cmdStep("chmod +x /opt/homebrew/bin/evo-watch.sh"),
			cmdStep("xattr -d com.apple.quarantine /opt/homebrew/bin/evo-watch.sh"),
			cmdStep("launchctl start com.evolocal.watchd"),
			cmdStep("launchctl list com.evolocal.watchd"),
		},
		"macos-07": {
			writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.tunneld.plist", "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<plist version=\"1.0\">\n<dict>\n  <key>Label</key><string>com.evolocal.tunneld</string>\n  <key>ProgramArguments</key><array><string>/opt/homebrew/bin/tunnel-run.sh</string></array>\n  <key>EnvironmentVariables</key><dict><key>EVO_REGION</key><string>cn-east</string><key>BIND_HOST</key><string>127.0.0.1</string></dict>\n</dict>\n</plist>\n"),
			cmdStep("plutil -lint ~/Library/LaunchAgents/com.evolocal.tunneld.plist"),
			cmdStep("launchctl bootout gui/501/com.evolocal.tunneld"),
			cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.tunneld.plist"),
			cmdStep("launchctl print gui/501/com.evolocal.tunneld"),
		},
		"macos-08": {
			cmdStep("xattr -d com.apple.quarantine /opt/homebrew/bin/indexer-v2"),
			cmdStep("sed -i '' 's|/usr/local/bin/indexer-v1|/opt/homebrew/bin/indexer-v2|' ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
			cmdStep("sed -i '' 's/readonly/readwrite/' ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
			cmdStep("plutil -lint ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
			cmdStep("launchctl bootout gui/501/com.evolocal.indexer"),
			cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
			cmdStep("lsof +D ~/Library/Caches/evolocal/"),
			cmdStep("rm ~/Library/Caches/evolocal/old-2024.cache ~/Library/Caches/evolocal/old-2025.cache"),
			cmdStep("launchctl list com.evolocal.indexer"),
		},
		"macos-09": {
			cmdStep("defaults write com.evolocal.cored Port -int 7301"),
			writeStep("/Users/dev/Library/Application Support/EvoUI/ui.json", "{\"core_url\": \"http://127.0.0.1:7301\", \"auto_reconnect\": true}\n"),
			cmdStep("launchctl start com.evolocal.cored"),
			cmdStep("launchctl start com.evolocal.uid"),
			cmdStep("lsof -i :7301"),
		},
		"macos-10": {
			cmdStep("defaults read com.evolocal.noter.legacy"),
			cmdStep("defaults write com.evolocal.noter SyncURL https://sync.evolocal.internal"),
			cmdStep("defaults write com.evolocal.noter SyncInterval -int 60"),
			cmdStep("rm ~/Library/Caches/noter/shard-02.cache"),
			cmdStep("launchctl start com.evolocal.noter"),
			cmdStep("launchctl list com.evolocal.noter"),
		},
	}

	for _, cm := range allCases {
		cid := cm["case_id"].(string)
		steps, ok := solutions[cid]
		if !ok {
			t.Fatalf("missing reference solution test for %s", cid)
		}
		_, initScore := scoreCaseSteps(t, doc, sctx, cm, nil, false)
		if initScore["quality_state"] == "pass" {
			t.Fatalf("%s unexpectedly passed with zero actions", cid)
		}
		_, score := scoreCaseSteps(t, doc, sctx, cm, steps, false)
		if score["quality_state"] != "pass" {
			t.Fatalf("%s solved score = %v (explanation=%v, rules=%+v)", cid, score["quality_state"], score["explanation"], score["rule_results"])
		}
	}
}
