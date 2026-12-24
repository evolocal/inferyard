package pages

import (
	"encoding/json"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
)

func TestSplashBrandIconParamsAndHardwareDrawerHeadless(t *testing.T) {
	// 1. Brand icon loads cleanly & device label resolves.
	if svg := brandSVG("splash.svg").get(); svg == nil {
		t.Fatal("expected splash.svg to parse cleanly")
	}
	if got := deviceLabel("splash"); got != "Splash" {
		t.Fatalf("deviceLabel(splash) = %q, want Splash", got)
	}

	t.Cleanup(core.SetTestHostDarwinHardware(func() (string, string) { return "26.4", "Apple M4 Pro" }))

	splashEng := core.EngineAsset{
		Name:    "Splash · 1.9.1",
		Family:  "splash",
		Kind:    "legacy_binary",
		Backend: "metal",
		Version: "1.9.1",
		Path:    "/engines/splash-1.9.1/splash",
	}
	ggufModel := core.ModelAsset{
		Name:      "Qwen3-8B-Q4_K_M.gguf",
		Path:      "/models/Qwen3-8B-Q4_K_M.gguf",
		Format:    "gguf",
		Available: true,
	}

	// 2. Dashboard launchSummaryLine displays Splash (Metal) for bare-binary Splash.
	sDash := newRegistryState("benchmarks", []core.EngineAsset{splashEng}, []core.ModelAsset{ggufModel})
	sDash.engine, sDash.model = splashEng.Name, ggufModel.Name
	if summary := launchSummaryLine(sDash); !strings.Contains(summary, tr("dashboard.exec.backend_splash_metal")) {
		t.Fatalf("launchSummaryLine(splash) = %q, expected %q", summary, tr("dashboard.exec.backend_splash_metal"))
	}

	// 3. Service params drawer renders Splash tuning section, options, and accurate command preview.
	qwen4Model := core.ModelAsset{
		Name:      "Qwen4-35B-A3B-UD-Q4_K_M.gguf",
		Path:      "/models/Qwen4-35B-A3B-UD-Q4_K_M.gguf",
		Format:    "gguf",
		Available: true,
	}
	sParams := newRegistryState("services", []core.EngineAsset{splashEng}, []core.ModelAsset{ggufModel, qwen4Model})
	sParams.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","os_version":"26.4","cpu_model":"Apple M4 Pro","apple_silicon":true,"unified_memory":true,"memory_total_bytes":51539607552}}`)
	sParams.serviceParams = serviceParamsDrawerState{
		open:               true,
		mode:               serviceParamsModePreset,
		engine:             splashEng.Name,
		model:              ggufModel.Name,
		lastLookupKey:      splashEng.Name + "\x00" + ggufModel.Name,
		contextPreset:      "8192",
		customContext:      "8192",
		portText:           "8000",
		splashKVFormat:     "int8",
		splashStateFormat:  "bf16",
		splashWeights:      "original",
		splashActivations:  "auto",
		splashVerifyRows:   "all",
		splashMaxConc:      "64",
		splashMaxMemory:    "32G",
		splashDisableANE:   true,
		splashLanguageOnly: true,
	}
	ttParams := renderThemed(sParams.view, 1280, 1800)
	defer ttParams.Close()
	requireTexts(t, ttParams, tr("services.params.tuning.splash_title"), tr("services.params.splash_kv_format_label"), tr("services.params.splash_disable_ane_label"))

	preview := sParams.buildServiceParamsCommandPreview(ggufModel, true, core.StandaloneStartRequest{ContextSize: 8192, Port: 8000})
	for _, want := range []string{
		"/engines/splash-1.9.1/splash serve --model local/Qwen3-8B-Q4_K_M --model-dir /models/Qwen3-8B-Q4_K_M.gguf --served-model-name Qwen3-8B-Q4_K_M --announce-served-name --max-context 8192 --host 127.0.0.1 --port 8000",
		"--kv-format int8",
		"--state-format bf16",
		"--weights original",
		"--activations auto",
		"--verify-rows all",
		"--max-concurrent-requests 64",
		"--max-memory 32G",
		"--disable-ane",
		"--language-only",
	} {
		if !strings.Contains(preview, want) {
			t.Fatalf("Splash command preview %q missing %q", preview, want)
		}
	}

	// Valid HF owner/repo:variant served name passes directly to --model without redundant alias flags.
	sParams.managedServices = []core.EngineState{{
		ServiceID:   "svc-splash-hf",
		State:       "running",
		ModelName:   qwen4Model.Name,
		ServedModel: "unsloth/Qwen4-35B-A3B-GGUF:UD-Q4_K_M",
		EngineName:  splashEng.Name,
		Family:      "splash",
		Port:        8001,
	}}
	sParams.serviceParams = serviceParamsDrawerState{
		open:           true,
		mode:           serviceParamsModeRunning,
		serviceID:      "svc-splash-hf",
		engine:         splashEng.Name,
		model:          qwen4Model.Name,
		lastLookupKey:  splashEng.Name + "\x00" + qwen4Model.Name,
		contextPreset:  "16384",
		customContext:  "16384",
		portText:       "8001",
		splashKVFormat: "nvfp4",
		splashMaxConc:  "4",
	}
	hfPreview := sParams.buildServiceParamsCommandPreview(qwen4Model, true, core.StandaloneStartRequest{ContextSize: 16384, Port: 8001})
	for _, want := range []string{
		"/engines/splash-1.9.1/splash serve --model unsloth/Qwen4-35B-A3B-GGUF:UD-Q4_K_M --model-dir /models/Qwen4-35B-A3B-UD-Q4_K_M.gguf --max-context 16384 --host 127.0.0.1 --port 8001",
		"--kv-format nvfp4",
		"--max-concurrent-requests 4",
	} {
		if !strings.Contains(hfPreview, want) {
			t.Fatalf("Splash HF repo command preview %q missing %q", hfPreview, want)
		}
	}
	if strings.Contains(hfPreview, "--served-model-name") || strings.Contains(hfPreview, "--announce-served-name") {
		t.Fatalf("Splash HF repo command preview %q should not emit redundant alias flags", hfPreview)
	}

	// Served names with whitespace or URL delimiters are sanitized in the preview alias.
	sParams.managedServices = []core.EngineState{{
		ServiceID:   "svc-splash-spaced",
		State:       "running",
		ModelName:   qwen4Model.Name,
		ServedModel: "Qwen4 35B A3B GSQ-RCO?Q2#X",
		EngineName:  splashEng.Name,
		Family:      "splash",
		Port:        8002,
	}}
	sParams.serviceParams = serviceParamsDrawerState{
		open:           true,
		mode:           serviceParamsModeRunning,
		serviceID:      "svc-splash-spaced",
		engine:         splashEng.Name,
		model:          qwen4Model.Name,
		lastLookupKey:  splashEng.Name + "\x00" + qwen4Model.Name,
		contextPreset:  "8192",
		customContext:  "8192",
		portText:       "8002",
		splashKVFormat: "int8",
		splashMaxConc:  "4",
	}
	spacedPreview := sParams.buildServiceParamsCommandPreview(qwen4Model, true, core.StandaloneStartRequest{ContextSize: 8192, Port: 8002})
	wantSpaced := "/engines/splash-1.9.1/splash serve --model local/Qwen4-35B-A3B-GSQ-RCO-Q2-X --model-dir /models/Qwen4-35B-A3B-UD-Q4_K_M.gguf --served-model-name Qwen4-35B-A3B-GSQ-RCO-Q2-X --announce-served-name --max-context 8192 --host 127.0.0.1 --port 8002"
	if !strings.Contains(spacedPreview, wantSpaced) {
		t.Fatalf("Splash spaced alias command preview %q missing %q", spacedPreview, wantSpaced)
	}
	if strings.Contains(spacedPreview, "Qwen4 35B") || strings.Contains(spacedPreview, "?Q2#X") {
		t.Fatalf("Splash spaced alias command preview %q still contains unsanitized alias", spacedPreview)
	}

	// Leading URL delimiters sanitize to a leading '-' alias, emitted with the attached flag form.
	sParams.managedServices = []core.EngineState{{
		ServiceID:   "svc-splash-leading-delim",
		State:       "running",
		ModelName:   qwen4Model.Name,
		ServedModel: "#Qwen4 35B",
		EngineName:  splashEng.Name,
		Family:      "splash",
		Port:        8003,
	}}
	sParams.serviceParams = serviceParamsDrawerState{
		open:           true,
		mode:           serviceParamsModeRunning,
		serviceID:      "svc-splash-leading-delim",
		engine:         splashEng.Name,
		model:          qwen4Model.Name,
		lastLookupKey:  splashEng.Name + "\x00" + qwen4Model.Name,
		contextPreset:  "8192",
		customContext:  "8192",
		portText:       "8003",
		splashKVFormat: "int8",
		splashMaxConc:  "4",
	}
	leadingPreview := sParams.buildServiceParamsCommandPreview(qwen4Model, true, core.StandaloneStartRequest{ContextSize: 8192, Port: 8003})
	wantLeading := "/engines/splash-1.9.1/splash serve --model local/Qwen4-35B --model-dir /models/Qwen4-35B-A3B-UD-Q4_K_M.gguf --served-model-name=-Qwen4-35B --announce-served-name --max-context 8192 --host 127.0.0.1 --port 8003"
	if !strings.Contains(leadingPreview, wantLeading) {
		t.Fatalf("Splash leading delimiter command preview %q missing %q", leadingPreview, wantLeading)
	}
	if strings.Contains(leadingPreview, "--served-model-name -Qwen4-35B") || strings.Contains(leadingPreview, "#Qwen4") {
		t.Fatalf("Splash leading delimiter command preview %q contains unsafe alias flag", leadingPreview)
	}

	// 4. Engines/Downloads catalog drawer renders Splash cleanly on compatible M4/macOS 26.4 and warns on M2.
	sComp := readyState("engines")
	sComp.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","os_version":"26.4","cpu_model":"Apple M4 Pro","apple_silicon":true,"unified_memory":true,"memory_total_bytes":51539607552}}`)
	sComp.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	ttComp := renderThemed(sComp.view, 1280, 2200)
	defer ttComp.Close()
	overlayClickSettle(t, ttComp, trf("downloads.engines.versions_urls_label", "id", "splash"))
	requireTexts(t, ttComp, "Splash", "brew install incoai/tap/splash", tr("downloads.engine_drawer.install_version"))

	// Incompatible Apple M2 host shows hardware requirement badge and drawer warning, disabling direct download.
	sM2 := readyState("engines")
	sM2.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","os_version":"26.4","cpu_model":"Apple M2 Pro","apple_silicon":true,"unified_memory":true,"memory_total_bytes":34359738368}}`)
	sM2.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	ttM2 := renderThemed(sM2.view, 1280, 2200)
	defer ttM2.Close()
	requireTexts(t, ttM2, trf("downloads.engine_drawer.hardware_badge", "requirement", "Apple M3+"))
	overlayClickSettle(t, ttM2, trf("downloads.engines.versions_urls_label", "id", "splash"))
	requireTexts(t, ttM2, trf("downloads.engine_drawer.hardware_mismatch", "requirement", "Apple M3+"), tr("downloads.action.open_download_page"))
}
