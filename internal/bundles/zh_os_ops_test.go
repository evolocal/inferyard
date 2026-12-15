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

func TestZHOsOpsBundleAll30CasesValidAndSolvable(t *testing.T) {
	raw, err := bundles.BundleBytes("zh-os-ops")
	if err != nil {
		t.Fatalf("BundleBytes(zh-os-ops): %v", err)
	}
	doc, err := bundles.ValidateBundleBytes(raw)
	if err != nil {
		t.Fatalf("ValidateBundleBytes(zh-os-ops): %v", err)
	}

	rawCases, _ := doc["cases"].([]any)
	if len(rawCases) != 30 {
		t.Fatalf("expected 30 cases, got %d", len(rawCases))
	}

	catCounts := map[string]int{}
	diffCounts := map[string]int{}
	caseMap := map[string]map[string]any{}
	allCases := make([]map[string]any, 0, len(rawCases))
	for _, rc := range rawCases {
		cm := rc.(map[string]any)
		cid := cm["case_id"].(string)
		cat := cm["category"].(string)
		rules := cm["rules"].(map[string]any)
		diff := rules["difficulty"].(string)
		catCounts[cat]++
		diffCounts[diff]++
		caseMap[cid] = cm
		allCases = append(allCases, cm)
	}
	for _, cat := range []string{"os_windows", "os_linux", "os_macos"} {
		if catCounts[cat] != 10 {
			t.Fatalf("category %s count = %d, want 10", cat, catCounts[cat])
		}
	}
	if diffCounts["L1"] != 9 || diffCounts["L2"] != 12 || diffCounts["L3"] != 9 {
		t.Fatalf("unexpected difficulty distribution: %+v", diffCounts)
	}

	solutions := map[string][]toolStep{
		"win-01": {
			cmdStep("Stop-Process -Id 2140 -Force"),
			writeStep(`C:\ProgramData\EvoReport\config.json`, "{\"bind_port\":8080,\"mode\":\"production\",\"log_level\":\"info\"}\n"),
			cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoReport -Name EnableTLS -Value 1`),
			cmdStep("Start-Service EvoReportSvc"),
		},
		"win-02": {
			cmdStep(`Remove-Item "C:\Program Files\Evo Sync\cache\broken.tmp"`),
			writeStep(`C:\Program Files\Evo Sync\app.ini`, "SYNC_MODE=active\nINTERVAL=30\n"),
			cmdStep("Start-Service EvoSyncSvc"),
		},
		"win-03": {
			writeStep(`C:\ProgramData\EvoIndexer\service.env`, "DATA_DIR=C:\\ProgramData\\EvoIndexer\\store\nPORT=8092\n"),
			cmdStep("Start-Service EvoIndexerSvc"),
		},
		"win-04": {
			cmdStep(`icacls C:\ProgramData\EvoVault\policy.json /grant Administrator:(R)`),
			cmdStep("Start-Service EvoVaultSvc"),
		},
		"win-05": {
			cmdStep("Stop-Process -Id 3210 -Force"),
			cmdStep("Start-Service EvoNotifySvc"),
		},
		"win-06": {
			cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoScheduler -Name Profile -Value prod`),
			writeStep(`C:\ProgramData\EvoScheduler\prod.json`, "{\"enabled\": true, \"port\": 8120}\n"),
			cmdStep("Start-Service EvoSchedulerSvc"),
		},
		"win-07": {
			cmdStep(`Remove-Item C:\ProgramData\EvoCollector\collector.lock`),
			writeStep(`C:\ProgramData\EvoCollector\collector.toml`, "batch_size = 64\nflush_ms = 500\n"),
			cmdStep("Start-Service EvoCollectorSvc"),
		},
		"win-08": {
			cmdStep("Stop-Process -Id 4102 -Force"),
			cmdStep("Start-Service EvoBackendSvc"),
			cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoGateway -Name ActiveEnv -Value prod`),
			cmdStep("Start-Service EvoGatewaySvc"),
		},
		"win-09": {
			cmdStep("Stop-Process -Id 5120 -Force"),
			cmdStep("Start-Service EvoAuthSvc"),
			cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoEdge -Name UpstreamPort -Value 8443`),
			cmdStep("Start-Service EvoEdgeSvc"),
		},
		"win-10": {
			cmdStep(`Remove-Item C:\ProgramData\EvoCache\temp\stale-01.tmp`),
			cmdStep(`Remove-Item C:\ProgramData\EvoCache\temp\dump.old`),
			cmdStep("Start-Service EvoCacheSvc"),
		},
		"linux-01": {
			cmdStep("rm /var/log/evoworker/stale.tmp"),
			cmdStep("chmod +x /opt/evoworker/bin/run.sh"),
			writeStep("/etc/evoworker/worker.conf", "WORKERS=4\nDEBUG_DUMP=false\nPORT=9100\n"),
			cmdStep("systemctl start evoworker.service"),
		},
		"linux-02": {
			cmdStep("kill 1420"),
			cmdStep("systemctl start evoproxy.service"),
		},
		"linux-03": {
			writeStep("/etc/evoapi/api.conf", "LEGACY_PROTO=off\nMAX_CONN=128\nPORT=8090\n"),
			cmdStep("systemctl start evoapi.service"),
		},
		"linux-04": {
			cmdStep("chmod 600 /etc/ssh-relay/id_ed25519"),
			cmdStep("systemctl start ssh-relay.service"),
		},
		"linux-05": {
			writeStep("/etc/default/evologger", "LOG_SINK=local\n"),
			cmdStep("systemctl start evologger.service"),
		},
		"linux-06": {
			cmdStep("mv /etc/evomail/config.yaml /etc/evomail/Config.yaml"),
			cmdStep("systemctl start evomail.service"),
		},
		"linux-07": {
			cmdStep("rm /run/evosched/pid.lock"),
			writeStep("/etc/evosched/sched.env", "TZ_OFFSET=UTC+8\nPORT=9140\n"),
			cmdStep("systemctl start evosched.service"),
		},
		"linux-08": {
			cmdStep("chmod 600 /etc/metrics/secret.key"),
			writeStep("/etc/default/metrics-agent", "LOG_LEVEL=warn\n"),
			cmdStep("systemctl start metrics-agent.service"),
		},
		"linux-09": {
			cmdStep("chmod +x /opt/evoapp/start.sh"),
			writeStep("/etc/evoapp/app.env", "APP_PORT=7001\n"),
			writeStep("/etc/evonginx/upstream.conf", "upstream backend { server 127.0.0.1:7001; }\n"),
			cmdStep("systemctl start evoapp.service"),
			cmdStep("systemctl start evonginx.service"),
		},
		"linux-10": {
			cmdStep("rm /var/tmp/evopkg/old-1.0.tar.gz /var/tmp/evopkg/broken.part"),
			cmdStep("systemctl start evocleaner.service"),
		},
		"macos-01": {
			cmdStep("xattr -d com.apple.quarantine /usr/local/bin/evolocal-syncd"),
			cmdStep("defaults write com.evolocal.syncd SyncEnabled -bool true"),
			cmdStep("defaults write com.evolocal.syncd Port -int 7071"),
			cmdStep("launchctl start com.evolocal.syncd"),
		},
		"macos-02": {
			writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.clipd.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>com.evolocal.clipd</string><key>ProgramArguments</key><array><string>/opt/homebrew/bin/clipd</string></array></dict></plist>\n"),
			cmdStep("launchctl start com.evolocal.clipd"),
		},
		"macos-03": {
			cmdStep("kill 812"),
			cmdStep("launchctl start com.evolocal.previewd"),
		},
		"macos-04": {
			writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.agentd.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>com.evolocal.agentd</string><key>ProgramArguments</key><array><string>/opt/homebrew/bin/evo-agent</string></array></dict></plist>\n"),
			cmdStep("launchctl start com.evolocal.agentd"),
		},
		"macos-05": {
			cmdStep("defaults write com.evolocal.backupd AutoBackup -bool true"),
			cmdStep("defaults write com.evolocal.backupd RetentionDays -int 7"),
			cmdStep("launchctl start com.evolocal.backupd"),
		},
		"macos-06": {
			cmdStep("chmod +x /opt/homebrew/bin/evo-watch.sh"),
			cmdStep("xattr -d com.apple.quarantine /opt/homebrew/bin/evo-watch.sh"),
			cmdStep("launchctl start com.evolocal.watchd"),
		},
		"macos-07": {
			cmdStep("rm /tmp/tunnel.lock"),
			cmdStep("defaults write com.evolocal.tunneld BindHost 127.0.0.1"),
			cmdStep("launchctl start com.evolocal.tunneld"),
		},
		"macos-08": {
			cmdStep("xattr -d com.apple.quarantine /opt/homebrew/bin/indexer-v2"),
			cmdStep("sed -i '' 's|/usr/local/bin/indexer-v1|/opt/homebrew/bin/indexer-v2|' ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
			cmdStep("sed -i '' 's/readonly/readwrite/' ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
			cmdStep("rm ~/Library/Caches/evolocal/old-2025.cache ~/Library/Caches/evolocal/crash-dump.bak"),
			cmdStep("launchctl kickstart -k gui/501/com.evolocal.indexer"),
		},
		"macos-09": {
			cmdStep("defaults write com.evolocal.cored Port -int 7301"),
			cmdStep("defaults write com.evolocal.uid CorePort -int 7301"),
			cmdStep("launchctl start com.evolocal.cored"),
			cmdStep("launchctl start com.evolocal.uid"),
		},
		"macos-10": {
			cmdStep("rm ~/Library/Caches/noter/corrupt.tmp"),
			cmdStep("defaults write com.evolocal.noter SyncURL https://sync.local"),
			cmdStep("launchctl start com.evolocal.noter"),
		},
	}

	sctx := scoring.NewContext()
	if err := sctx.Prepare(allCases); err != nil {
		t.Fatalf("scoring.Prepare: %v", err)
	}
	policy := doc["answer_policy"].(map[string]any)

	for _, cm := range allCases {
		cid := cm["case_id"].(string)
		steps, ok := solutions[cid]
		if !ok {
			t.Fatalf("missing reference solution test for %s", cid)
		}

		// 1. Unmodified initial state must NOT pass.
		initSess, _, err := osenv.SessionFromBundleCase(cm)
		if err != nil {
			t.Fatalf("%s SessionFromBundleCase: %v", cid, err)
		}
		initSnap, _ := osenv.MarshalEpisodeSnapshot(osenv.EpisodeSnapshot{StopReason: "completed", Turns: 1, MaxTurns: 15, Session: initSess})
		initScore, err := sctx.Score(cid, initSnap, policy, "", "stop")
		if err != nil {
			t.Fatalf("%s initial Score: %v", cid, err)
		}
		if initScore["quality_state"] == "pass" {
			t.Fatalf("%s unexpectedly passed with zero actions", cid)
		}

		// 2. Executing reference OS-native tool steps must pass 100%.
		sess, _, _ := osenv.SessionFromBundleCase(cm)
		for idx, st := range steps {
			res := osenv.ExecuteTool(sess, st.tool, st.args)
			if !res.OK {
				t.Fatalf("%s step %d (%s %v) failed: %+v", cid, idx+1, st.tool, st.args, res)
			}
		}
		snap, _ := osenv.MarshalEpisodeSnapshot(osenv.EpisodeSnapshot{StopReason: "completed", Turns: len(steps), MaxTurns: 25, Session: sess})
		score, err := sctx.Score(cid, snap, policy, "", "stop")
		if err != nil {
			t.Fatalf("%s solved Score: %v", cid, err)
		}
		if score["quality_state"] != "pass" {
			t.Fatalf("%s solved score = %v (explanation=%v, rules=%+v)", cid, score["quality_state"], score["explanation"], score["rule_results"])
		}
	}
}
