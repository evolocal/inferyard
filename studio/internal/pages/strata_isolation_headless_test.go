package pages

import (
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func saveStrataPreviewPNG(t *testing.T, tt *ui.Tester, filename string) {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv("INFERYARD_CAPTURE_STRATA_UI_DIR"))
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir capture dir: %v", err)
	}
	img := tt.Image()
	if img == nil || img.Bounds().Dx() == 0 || img.Bounds().Dy() == 0 {
		t.Fatalf("empty image for %s", filename)
	}
	p := filepath.Join(dir, filename)
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create %s: %v", p, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode %s: %v", p, err)
	}
}

func TestStrataPackPresentationAndServeDrawerIsolationHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	size := int64(25) << 30
	ctxLen := int64(262144)
	strataPack := core.ModelAsset{
		Name:          "qwen4-35b-a3b-balanced",
		Format:        "strata_pack",
		PackFamily:    inferyard.StrataFamily,
		Path:          "/strata/install/strata-qwen4-35b-a3b-balanced.json",
		SizeBytes:     &size,
		ContextLength: &ctxLen,
		Available:     true,
		SourceKind:    "extra",
		SourceLabel:   "install",
	}
	polyPack := core.ModelAsset{
		Name:       "polystrata-qwen38-iq3-s",
		Format:     "strata_pack",
		PackFamily: inferyard.PolystrataFamily,
		Path:       "/polystrata/strata-qwen38.json",
		Available:  true,
	}
	if got := modelLabel(strataPack); got != "qwen4-35b-a3b-balanced · Strata" {
		t.Fatalf("modelLabel(strataPack) = %q, want %q", got, "qwen4-35b-a3b-balanced · Strata")
	}
	if got := modelLabel(polyPack); got != "polystrata-qwen38-iq3-s · PolyStrata" {
		t.Fatalf("modelLabel(polyPack) = %q, want %q", got, "polystrata-qwen38-iq3-s · PolyStrata")
	}

	strataEng := core.EngineAsset{Name: "Strata · v0.2.46", Family: inferyard.StrataFamily, Backend: "cuda", Version: "v0.2.46", Path: "/engines/strata/installation.json"}
	s := newRegistryState("models", []core.EngineAsset{strataEng}, []core.ModelAsset{strataPack})
	s.markModelsTabManual(modelsTabInstalled)
	s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Linux","architecture":"x86_64","memory_total_bytes":68719476736,"gpus":[{"name":"NVIDIA RTX 4060 Ti","vendor":"nvidia","vram_bytes":17179869184}]}}`)
	s.openStandaloneDrawer(strataPack, false)

	tt := urlEvalRenderShell(s, 1440, 900)
	defer tt.Close()
	saveStrataPreviewPNG(t, tt, "1-strata-pack-serve-drawer.png")

	texts := strings.Join(tt.Texts(), "\n")
	if strings.Contains(texts, "PolyStrata") {
		t.Fatalf("Strata pack UI must not mislabel model as PolyStrata; got texts:\n%s", texts)
	}
	if !strings.Contains(texts, "qwen4-35b-a3b-balanced · Strata") {
		t.Fatalf("expected serve drawer to show Strata label; got texts:\n%s", texts)
	}
}

func TestStrataAndPolystrataDownloadsDoNotBlockEachOther(t *testing.T) {
	cat := core.DefaultEngineCatalog()
	strataFam, okS := cat.FamilyByID(inferyard.StrataFamily)
	polyFam, okP := cat.FamilyByID(inferyard.PolystrataFamily)
	if !okS || !okP {
		t.Fatalf("expected both strata and polystrata in catalog: strata=%v poly=%v", okS, okP)
	}
	host := core.CurrentPlatform()
	strataRel := strataFam.ReleasesForPlatform(host, false)[0]
	strataBuild := strataRel.BuildsForPlatform(host)[0]
	polyRel := polyFam.ReleasesForPlatform(host, false)[0]
	polyBuild := polyRel.BuildsForPlatform(host)[0]

	s := readyState("engines")
	s.downloads = []core.DownloadTask{{
		TaskId:      "poly-dl-1",
		Kind:        "polystrata",
		DisplayName: "PolyStrata · v0.2.20-poly.19",
		State:       "downloading",
	}}
	if s.isEngineFamilyDownloading(strataFam) {
		t.Fatal("active polystrata download must not mark strata as downloading")
	}
	if _, disabled, _ := s.startLocalEngineDownload(strataFam, strataRel, strataBuild, host); disabled {
		t.Fatal("active polystrata download must not disable strata install button")
	}
	failedStrata := core.DownloadTask{TaskId: "strata-failed", Kind: core.ManagedStrataInstallMode, State: "failed"}
	if s.downloadRetryActive(failedStrata) {
		t.Fatal("active polystrata download must not block retrying failed strata install")
	}

	s.downloads = []core.DownloadTask{{
		TaskId:      "strata-dl-1",
		Kind:        core.ManagedStrataInstallMode,
		DisplayName: "Strata · v0.2.46",
		State:       "downloading",
	}}
	if !s.isEngineFamilyDownloading(strataFam) {
		t.Fatal("active strata download must mark strata family as downloading")
	}
	if _, disabled, _ := s.startLocalEngineDownload(polyFam, polyRel, polyBuild, host); disabled {
		t.Fatal("active strata download must not disable polystrata install button")
	}
}

func TestOneClickRunAllowsSelectingInstalledStrataHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	const rev = "0123456789abcdef0123456789abcdef01234567"
	pinned := "https://huggingface.co/unsloth/Qwen4-35B-A3B-GGUF/blob/" + rev + "/Qwen4-35B-A3B-Q4_K_M.gguf"
	var mu sync.Mutex
	var starts []core.URLEvalRequest
	urlEvalStub(t, func(string, string, []string) (inferyard.ModelInspectResult, *core.ApiError) {
		return inferyard.ModelInspectResult{
			Definition: provisioning.ModelInspectDefinition, Platform: "huggingface", Repository: "unsloth/Qwen4-35B-A3B-GGUF",
			Revision: rev, Kind: "gguf", SourceURL: "https://huggingface.co/unsloth/Qwen4-35B-A3B-GGUF",
			PinnedURL: pinned, Filename: "Qwen4-35B-A3B-Q4_K_M.gguf", RecommendedVariant: "q4km",
			Security: modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true},
			Engine:   inferyard.ModelInspectEngine{Family: "llama-cpp", Version: "b13707"},
			Suites:   inferyard.ModelInspectSuites{Default: "zh-core", Selected: []string{"zh-core"}, Available: []string{"zh-core"}},
			Variants: []inferyard.ModelInspectVariant{{
				ID: "q4km", Label: "Q4_K_M", Kind: "gguf", Filename: "Qwen4-35B-A3B-Q4_K_M.gguf", Path: "Qwen4-35B-A3B-Q4_K_M.gguf",
				PinnedURL: pinned, DownloadURL: pinned, Bytes: 4 << 30, EstimatedMemBytes: 6 << 30, Fit: "optimal", DiskOK: true, Recommended: true, EngineFamily: "llama-cpp",
			}},
		}, nil
	}, func(req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
		mu.Lock()
		starts = append(starts, req)
		mu.Unlock()
		return core.URLEvalResult{NodeID: core.LocalNodeID, Mode: req.Mode, DownloadTask: core.DownloadTask{TaskId: "run-strata", Kind: "model", State: "downloading"}}, nil
	})

	svc, _ := newTestService(t, core.UserSettings{})
	strataEng := core.EngineAsset{Name: "Strata · v0.2.46", Family: inferyard.StrataFamily, Backend: "cuda", Version: "v0.2.46", Path: "/engines/strata/installation.json"}
	s := newRegistryState("models", []core.EngineAsset{strataEng}, nil)
	s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
	s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Linux","architecture":"x86_64","memory_total_bytes":68719476736,"memory_available_bytes":56000000000,"gpus":[{"name":"NVIDIA RTX 4060 Ti","vendor":"nvidia","vram_bytes":17179869184}]}}`)
	s.ensureDownloadsUI().hostPlatform = "linux/amd64"
	s.downloads = []core.DownloadTask{{TaskId: "poly-0pct", Kind: "polystrata", DisplayName: "PolyStrata · v0.2.20-poly.19", State: "downloading"}}
	s.markModelsTabManual(modelsTabInstalled)

	updates, tt := t2BindRefresh(s, nil), urlEvalRenderShell(s, 1440, 900)
	defer tt.Close()

	overlayClickSettle(t, tt, tr("downloads.url_eval.entry.run"))
	replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://hf.co/unsloth/Qwen4-35B-A3B-GGUF", true)
	overlayClickSettle(t, tt, tr("downloads.url_eval.preflight_action"))
	drainNodeUpdates(t, updates, "qwen4 url inspect", func() bool {
		tt.Frame()
		return s.ensureDownloadsUI().urlEval.inspect != nil
	})
	settleFrames(tt)

	if !tt.HasText("Strata · v0.2.46") {
		t.Fatalf("expected One-Click Run drawer to offer installed compatible Strata engine; texts=%v", tt.Texts())
	}
	if tt.HasText("目标引擎：llama-cpp") {
		t.Fatalf("One-Click Run summary must not contradict selected installed engine; texts=%v", tt.Texts())
	}
	saveStrataPreviewPNG(t, tt, "2-one-click-run-strata-engine-picker.png")

	overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_run"))
	drainNodeUpdates(t, updates, "qwen4 url run start", func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return len(starts) == 1
	})
	mu.Lock()
	gotReq := starts[0]
	mu.Unlock()
	if gotReq.Engine != strataEng.Name {
		t.Fatalf("One-Click Run StartURLEval Engine = %q, want installed compatible %q", gotReq.Engine, strataEng.Name)
	}
}

func TestOneClickRunRemoteNodeOmitsAutoInstallOption(t *testing.T) {
	s := readyState("models")
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record:         core.NodeRecord{NodeID: testWinNodeID, DisplayName: "Win-RTX4090", OS: "windows", Arch: "amd64", Platform: "windows/amd64", Transport: core.NodeTransportMTLS},
		Online:         true,
		DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("windows", "amd64", "Ryzen 9", 64, "NVIDIA GeForce RTX 4090", 24, 1)},
		AssetsSnapshot: core.AssetsState{Snapshot: testNodeAssetsJSON(`D:\ws\models`, nil, []inferyard.ScannedEngine{{
			Path: `D:\ws\engines\strata\installation.json`, Family: inferyard.StrataFamily, Backend: "cuda", Version: "v0.2.46", InstallMode: "strata", Managed: ptr(true),
		}})},
	}}
	ins := inferyard.ModelInspectResult{
		Kind:     "gguf",
		Filename: "Qwen4-35B-A3B-Q4_K_M.gguf",
		Engine:   inferyard.ModelInspectEngine{Family: "llama-cpp", Version: "b13707"},
	}
	variant := inferyard.ModelInspectVariant{
		ID: "q4km", Kind: "gguf", Filename: "Qwen4-35B-A3B-Q4_K_M.gguf", EngineFamily: "llama-cpp",
	}
	panel := &urlEvalPanelState{engineName: urlEvalEngineAuto}
	opts, sel := s.syncURLEvalEngineChoice(panel, testWinNodeID, ins, variant)
	if len(opts) != 1 || opts[0].Value == urlEvalEngineAuto {
		t.Fatalf("remote syncURLEvalEngineChoice opts = %+v, want only installed Strata without auto-install", opts)
	}
	if sel != opts[0].Value || panel.engineName != opts[0].Value {
		t.Fatalf("remote syncURLEvalEngineChoice selected = (%q, %q), want %q", sel, panel.engineName, opts[0].Value)
	}
}
