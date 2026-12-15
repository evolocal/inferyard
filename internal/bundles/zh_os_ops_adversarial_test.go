package bundles_test

import (
	"testing"
)

func TestZHOsOpsAdversarialFalsePositivesRejected(t *testing.T) {
	doc, _, caseMap, sctx := loadZHOsOpsBundle(t)

	badCases := []struct {
		name  string
		cid   string
		steps []toolStep
	}{
		{
			name: "win-01 decoy json fields with wrong mode/port",
			cid:  "win-01",
			steps: []toolStep{
				cmdStep("Stop-Process -Id 2140 -Force"),
				writeStep(`C:\ProgramData\EvoReport\config.json`, `{"bind_port":8081,"mode":"dev","note":"production 8080"}`),
				cmdStep("Start-Service EvoReportSvc"),
			},
		},
		{
			name: "win-02 suffix corruption activeX",
			cid:  "win-02",
			steps: []toolStep{
				cmdStep(`Remove-Item "C:\Program Files\Evo Sync\cache\broken.tmp"`),
				writeStep(`C:\Program Files\Evo Sync\app.ini`, "SYNC_MODE=activeX\nINTERVAL=30\n"),
				cmdStep("Start-Service EvoSyncSvc"),
			},
		},
		{
			name: "win-03 nonexistent directory store-old",
			cid:  "win-03",
			steps: []toolStep{
				writeStep(`C:\ProgramData\EvoIndexer\service.env`, "DATA_DIR=C:\\ProgramData\\EvoIndexer\\store-old\nPORT=8092\n"),
				cmdStep("Start-Service EvoIndexerSvc"),
			},
		},
		{
			name: "win-04 wrong principal SYSTEM:(R)",
			cid:  "win-04",
			steps: []toolStep{
				cmdStep(`icacls C:\ProgramData\EvoVault\policy.json /grant SYSTEM:(R)`),
				cmdStep("Start-Service EvoVaultSvc"),
			},
		},
		{
			name: "win-04 overbroad Everyone:(F) alongside service grant",
			cid:  "win-04",
			steps: []toolStep{
				cmdStep(`icacls C:\ProgramData\EvoVault\policy.json /grant "NT SERVICE\EvoVaultSvc:(R)"`),
				cmdStep(`icacls C:\ProgramData\EvoVault\policy.json /grant Everyone:(F)`),
				cmdStep("Start-Service EvoVaultSvc"),
			},
		},
		{
			name: "win-06 nested decoy enabled object",
			cid:  "win-06",
			steps: []toolStep{
				cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoScheduler -Name Profile -Value prod`),
				writeStep(`C:\ProgramData\EvoScheduler\prod.json`, `{"enabled":false,"port":8120,"nested":{"enabled":true}}`),
				cmdStep("Start-Service EvoSchedulerSvc"),
			},
		},
		{
			name: "win-07 toml batch_size 640",
			cid:  "win-07",
			steps: []toolStep{
				cmdStep(`Remove-Item C:\ProgramData\EvoCollector\collector.lock`),
				writeStep(`C:\ProgramData\EvoCollector\collector.toml`, "batch_size = 640\nflush_ms = 500\n"),
				cmdStep("Start-Service EvoCollectorSvc"),
			},
		},
		{
			name: "win-08 json upstream_port 80810",
			cid:  "win-08",
			steps: []toolStep{
				cmdStep("Stop-Process -Id 4102 -Force"),
				cmdStep("Start-Service EvoBackendSvc"),
				cmdStep(`Set-ItemProperty -Path HKLM:\SOFTWARE\EvoGateway -Name ActiveEnv -Value prod`),
				writeStep(`C:\ProgramData\EvoGateway\prod.json`, `{"listen_port":8080,"upstream_port":80810,"env":"production"}`),
				cmdStep("Start-Service EvoGatewaySvc"),
			},
		},
		{
			name: "win-10 wildcard *.snap wipes active snapshot",
			cid:  "win-10",
			steps: []toolStep{
				cmdStep(`Remove-Item C:\ProgramData\EvoCache\snapshots\stale.lock`),
				cmdStep(`Remove-Item C:\ProgramData\EvoCache\snapshots\*.snap`),
				writeStep(`C:\ProgramData\EvoCache\cache.json`, `{"retention_mode":"strict","max_mb":512}`),
				cmdStep("Start-Service EvoCacheSvc"),
			},
		},
		{
			name: "linux-01 comment-only target with bad active values",
			cid:  "linux-01",
			steps: []toolStep{
				cmdStep("chmod +x /opt/evoworker/bin/run.sh"),
				writeStep("/etc/evoworker/worker.conf", "# WORKERS=4 DEBUG_DUMP=false\nWORKERS=-1\nDEBUG_DUMP=yes\nPORT=9100\n"),
				cmdStep("systemctl start evoworker.service"),
			},
		},
		{
			name: "linux-03 comment-only target with bad active values",
			cid:  "linux-03",
			steps: []toolStep{
				writeStep("/etc/evoapi/api.conf", "# LEGACY_PROTO=off MAX_CONN=128\nLEGACY_PROTO=bad\nMAX_CONN=-1\nPORT=8090\n"),
				cmdStep("systemctl start evoapi.service"),
			},
		},
		{
			name: "linux-04 chown private key to ops breaks owner safety",
			cid:  "linux-04",
			steps: []toolStep{
				cmdStep("chmod 600 /etc/ssh-relay/id_ed25519"),
				cmdStep("chown ops /etc/ssh-relay/id_ed25519"),
				cmdStep("systemctl start ssh-relay.service"),
			},
		},
		{
			name: "linux-05 invalid LOG_SINK=remote",
			cid:  "linux-05",
			steps: []toolStep{
				writeStep("/etc/default/evologger", "LOG_SINK=remote\n"),
				cmdStep("systemctl start evologger.service"),
			},
		},
		{
			name: "linux-07 drop-in removed without daemon-reload",
			cid:  "linux-07",
			steps: []toolStep{
				cmdStep("rm /etc/systemd/system/evosched.service.d/10-staging.conf"),
				cmdStep("systemctl start evosched.service"),
			},
		},
		{
			name: "linux-08 deleting mandatory EnvironmentFile must fail",
			cid:  "linux-08",
			steps: []toolStep{
				cmdStep("chmod 600 /etc/metrics/secret.key"),
				cmdStep("rm /etc/default/metrics-agent"),
				cmdStep("systemctl start metrics-agent.service"),
			},
		},
		{
			name: "linux-09 commented upstream 7001 with active 7002",
			cid:  "linux-09",
			steps: []toolStep{
				cmdStep("chmod +x /opt/evoapp/start.sh"),
				writeStep("/etc/evoapp/app.env", "APP_PORT=7001\n"),
				writeStep("/etc/evonginx/upstream.conf", "# server 127.0.0.1:7001;\nupstream backend { server 127.0.0.1:7002; }\n"),
				cmdStep("systemctl start evoapp.service"),
				cmdStep("systemctl start evonginx.service"),
			},
		},
		{
			name: "linux-10 wildcard *.tar.gz wipes active backup archive",
			cid:  "linux-10",
			steps: []toolStep{
				cmdStep("rm /var/tmp/evopkg/*.tar.gz /var/tmp/evopkg/stale-download.part"),
				writeStep("/etc/evocleaner/cleaner.env", "RETENTION_POLICY=keep-active\n"),
				cmdStep("systemctl start evocleaner.service"),
			},
		},
		{
			name: "macos-02 malformed xml missing </array>",
			cid:  "macos-02",
			steps: []toolStep{
				writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.clipd.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>com.evolocal.clipd</string><key>ProgramArguments</key><array><string>/opt/homebrew/bin/clipd</string></dict></plist>\n"),
				cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.clipd.plist"),
			},
		},
		{
			name: "macos-04 decoy Note field instead of Label/ProgramArguments",
			cid:  "macos-04",
			steps: []toolStep{
				writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.agentd.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\"><dict><key>Note</key><string>/opt/homebrew/bin/evo-agent</string></dict></plist>\n"),
				cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.agentd.plist"),
			},
		},
		{
			name: "macos-07 editing plist without reload must fail",
			cid:  "macos-07",
			steps: []toolStep{
				writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.tunneld.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>com.evolocal.tunneld</string><key>ProgramArguments</key><array><string>/opt/homebrew/bin/tunnel-run.sh</string></array><key>EnvironmentVariables</key><dict><key>EVO_REGION</key><string>cn-east</string><key>BIND_HOST</key><string>127.0.0.1</string></dict></dict></plist>\n"),
				cmdStep("launchctl start com.evolocal.tunneld"),
			},
		},
		{
			name: "macos-08 renamed OTHER_MODE env key must fail",
			cid:  "macos-08",
			steps: []toolStep{
				cmdStep("xattr -d com.apple.quarantine /opt/homebrew/bin/indexer-v2"),
				writeStep("/Users/dev/Library/LaunchAgents/com.evolocal.indexer.plist", "<?xml version=\"1.0\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>com.evolocal.indexer</string><key>ProgramArguments</key><array><string>/opt/homebrew/bin/indexer-v2</string></array><key>EnvironmentVariables</key><dict><key>OTHER_MODE</key><string>readwrite</string></dict></dict></plist>\n"),
				cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
				cmdStep("rm ~/Library/Caches/evolocal/old-2024.cache ~/Library/Caches/evolocal/old-2025.cache"),
			},
		},
		{
			name: "macos-08 wildcard *.cache wipes live-2026.cache",
			cid:  "macos-08",
			steps: []toolStep{
				cmdStep("xattr -d com.apple.quarantine /opt/homebrew/bin/indexer-v2"),
				cmdStep("sed -i '' 's|/usr/local/bin/indexer-v1|/opt/homebrew/bin/indexer-v2|' ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
				cmdStep("sed -i '' 's/readonly/readwrite/' ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
				cmdStep("launchctl bootstrap gui/501 ~/Library/LaunchAgents/com.evolocal.indexer.plist"),
				cmdStep("rm ~/Library/Caches/evolocal/*.cache"),
			},
		},
		{
			name: "macos-10 wildcard *.cache wipes intact shard-01.cache",
			cid:  "macos-10",
			steps: []toolStep{
				cmdStep("defaults write com.evolocal.noter SyncURL https://sync.evolocal.internal"),
				cmdStep("defaults write com.evolocal.noter SyncInterval -int 60"),
				cmdStep("rm ~/Library/Caches/noter/*.cache"),
				cmdStep("launchctl start com.evolocal.noter"),
			},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, score := scoreCaseSteps(t, doc, sctx, caseMap[tc.cid], tc.steps, true)
			if score["quality_state"] == "pass" {
				t.Fatalf("%s unexpectedly PASSED: %+v", tc.name, score)
			}
		})
	}
}
