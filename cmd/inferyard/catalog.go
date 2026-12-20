package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"inferyard/internal/catalog"
	"inferyard/internal/evidence"
)

var (
	validCatalogIntents   = map[string]bool{"all": true, "balanced": true, "coding": true, "fast": true, "quality": true, "long_context": true}
	validCatalogCurations = map[string]bool{"all": true, "verified": true, "pending": true}
)

func runCatalog(args []string) int {
	return dispatchSubcommand("catalog", args,
		"list | recommend | verify | refresh | pending | plan-matrix | import-evidence | add | build-bundle",
		map[string]func([]string) int{
			"list":            func(a []string) int { return runCatalogRecommend("catalog list", "listed", a) },
			"recommend":       func(a []string) int { return runCatalogRecommend("catalog recommend", "recommended", a) },
			"verify":          runCatalogVerify,
			"refresh":         runCatalogRefresh,
			"pending":         runCatalogPending,
			"plan-matrix":     runCatalogPlanMatrix,
			"import-evidence": runCatalogImportEvidence,
			"add":             runCatalogAdd,
			"build-bundle":    runCatalogBuildBundle,
		})
}

func runCatalogRecommend(cmd, okStatus string, args []string) int {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	intent := fs.String("intent", "all", "intent filter: all | balanced | coding | fast | quality | long_context")
	curation := fs.String("curation", "all", "curation filter: all | verified | pending")
	engine := fs.String("engine", "all", "engine filter")
	onlyCompat := fs.Bool("only-compatible", false, "include only compatible artifacts")
	hardwareJSONPath := fs.String("hardware-json", "", "hardware snapshot JSON path")
	modelsDir := fs.String("models-dir", "", "models directory override")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	trimmedIntent, trimmedCuration := strings.TrimSpace(*intent), strings.TrimSpace(*curation)
	if !validCatalogIntents[trimmedIntent] {
		return emitArgumentError(cmd, "invalid --intent: "+trimmedIntent)
	}
	if !validCatalogCurations[trimmedCuration] {
		return emitArgumentError(cmd, "invalid --curation: "+trimmedCuration)
	}
	var hw catalog.HardwareProfile
	if path := strings.TrimSpace(*hardwareJSONPath); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return emitIOError(cmd, err)
		}
		var check map[string]any
		if err := json.Unmarshal(raw, &check); err != nil || check == nil {
			return emitBlocked(cmd, "hardware_json", "hardware-json must be a JSON object")
		}
		hw = catalog.ExtractHardwareProfile(raw)
	} else {
		cwd, _ := os.Getwd()
		hw = catalog.DetectLocalHardware(cwd)
	}
	opts := catalog.RecommendOptions{
		Intent: trimmedIntent, Curation: trimmedCuration, Engine: strings.TrimSpace(*engine), OnlyCompatible: *onlyCompat,
	}
	if dir := strings.TrimSpace(*modelsDir); dir != "" {
		snap, err := catalog.BuildRecommendationSnapshotFromProfile(canonicalPath(dir), hw, opts)
		if err != nil {
			return emitIOError(cmd, err)
		}
		return emitOK(cmd, okStatus, snap)
	}
	cat, ev, sourceKind, err := catalog.LoadBestCatalog()
	if err != nil {
		return emitIOError(cmd, err)
	}
	snap := catalog.RecommendCatalog(cat, ev, hw, opts)
	if sourceKind != "" {
		snap.SourceKind = sourceKind
	}
	return emitOK(cmd, okStatus, snap)
}

func runCatalogVerify(args []string) int {
	const cmd = "catalog verify"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	modelsDir := fs.String("models-dir", "", "models directory")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	report, err := catalog.VerifyModelsDir(strings.TrimSpace(*modelsDir))
	if err != nil {
		return emitIOError(cmd, err)
	}
	if len(report.Errors) > 0 {
		return emitResult(exitBlocked, commandResult{
			Command: cmd, Status: "invalid", Completeness: "incomplete", Limitations: []string{"catalog_invalid"}, Details: report,
		})
	}
	return emitOK(cmd, "verified", report)
}

func runCatalogRefresh(args []string) int {
	const cmd = "catalog refresh"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	targetURL := fs.String("url", "", "catalog bundle URL")
	expectedSHA := fs.String("expected-sha256", "", "expected bundle SHA-256")
	proxyOrigin := fs.String("proxy-origin", "", "proxy origin")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	res := catalog.RefreshRemoteWithOptions(context.Background(), catalog.RefreshOptions{
		URL: strings.TrimSpace(*targetURL), ExpectedSHA256: strings.TrimSpace(*expectedSHA), ProxyOrigin: strings.TrimSpace(*proxyOrigin),
	})
	switch res.Status {
	case "updated", "not_modified", "offline_fallback":
		return emitOK(cmd, res.Status, res)
	default:
		return emitResult(exitBlocked, commandResult{
			Command: cmd, Status: res.Status, Completeness: "incomplete", Limitations: []string{"catalog_refresh_failed"}, Details: res,
		})
	}
}

func runCatalogPending(args []string) int {
	const cmd = "catalog pending"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	platform := fs.String("platform", "", "platform filter: Darwin | Windows | Linux")
	suite := fs.String("suite", "zh-core", "benchmark suite")
	modelsDir := fs.String("models-dir", "", "models directory")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	if p := strings.TrimSpace(*platform); p != "" && p != "Darwin" && p != "Windows" && p != "Linux" {
		return emitArgumentError(cmd, "invalid --platform: "+p)
	}
	report, err := catalog.ListPending(strings.TrimSpace(*modelsDir), strings.TrimSpace(*platform), strings.TrimSpace(*suite))
	if err != nil {
		return emitIOError(cmd, err)
	}
	return emitOK(cmd, "listed", report)
}

func runCatalogBuildBundle(args []string) int {
	const cmd = "catalog build-bundle"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	modelsDir := fs.String("models-dir", "", "models directory")
	outPath := fs.String("out", "", "output catalog.bundle.json path (required)")
	shaOut := fs.String("sha256-out", "", "optional .sha256 output path")
	metaOut := fs.String("meta-out", "", "optional catalog-meta.json output path")
	sourceCommit := fs.String("source-commit", "", "optional git commit SHA")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	if strings.TrimSpace(*outPath) == "" {
		return emitArgumentError(cmd, "--out is required")
	}
	res, err := catalog.BuildCatalogBundle(canonicalPath(*modelsDir), catalog.BuildBundleOptions{
		OutPath: strings.TrimSpace(*outPath), SHA256Out: strings.TrimSpace(*shaOut),
		MetaOut: strings.TrimSpace(*metaOut), SourceCommit: strings.TrimSpace(*sourceCommit),
	})
	if err != nil {
		if strings.HasPrefix(err.Error(), "catalog validation failed:") {
			return emitBlocked(cmd, "catalog", err.Error())
		}
		return emitIOError(cmd, err)
	}
	return emitOK(cmd, "built", res)
}

func runCatalogPlanMatrix(args []string) int {
	const cmd = "catalog plan-matrix"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	nodeFlag := fs.String("node", "", "node identifier override")
	hardwareJSONFlag := fs.String("hardware-json", "", "hardware snapshot JSON path")
	assetsJSONFlag := fs.String("assets-json", "", "assets scan JSON path")
	suiteFlag := fs.String("suite", "zh-core", "benchmark suite")
	reasoningModeFlag := fs.String("reasoning-mode", "on", "reasoning mode: off | on")
	outFlag := fs.String("out", "", "optional output matrix plan JSON path")
	modelsDirFlag := fs.String("models-dir", "", "models directory override")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	if *reasoningModeFlag != "off" && *reasoningModeFlag != "on" {
		return emitArgumentError(cmd, fmt.Sprintf("invalid --reasoning-mode %q: choose from 'off', 'on'", *reasoningModeFlag))
	}
	var modelsDir, hardwareJSON, assetsJSON, outPath string
	if code, ok := resolveOptionalExecPaths(cmd, fs,
		struct{ name, raw string; dst *string }{"models-dir", *modelsDirFlag, &modelsDir},
		struct{ name, raw string; dst *string }{"hardware-json", *hardwareJSONFlag, &hardwareJSON},
		struct{ name, raw string; dst *string }{"assets-json", *assetsJSONFlag, &assetsJSON},
		struct{ name, raw string; dst *string }{"out", *outFlag, &outPath},
	); !ok {
		return code
	}
	bundle, status, err := catalog.PlanPendingMatrixCommand(catalog.PlanMatrixCommandOptions{
		ModelsDir: modelsDir, HardwareJSON: hardwareJSON, AssetsJSON: assetsJSON, Node: *nodeFlag,
		Suite: *suiteFlag, ReasoningMode: *reasoningModeFlag, ExpectedVersion: effectiveVersion(), OutPath: outPath,
	})
	if err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{})
	}
	return emitOK(cmd, status, bundle)
}

func runCatalogImportEvidence(args []string) int {
	const cmd = "catalog import-evidence"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	reportFlag := fs.String("report", "", "matrix-summary.json or studio.json path (required)")
	artifactIDFlag := fs.String("artifact-id", "", "optional artifact_id override")
	modelsDirFlag := fs.String("models-dir", "", "models directory override")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"report"}}); !ok {
		return code
	}
	var reportPath, modelsDir string
	if code, ok := resolveOptionalExecPaths(cmd, fs,
		struct{ name, raw string; dst *string }{"report", *reportFlag, &reportPath},
		struct{ name, raw string; dst *string }{"models-dir", *modelsDirFlag, &modelsDir},
	); !ok {
		return code
	}
	res, err := catalog.ImportEvidence(reportPath, catalog.ImportEvidenceOptions{ModelsDir: modelsDir, ArtifactID: *artifactIDFlag})
	if err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{})
	}
	if len(res.Imported) == 0 {
		return emitResult(exitBlocked, commandResult{
			Command: cmd, Status: "rejected", Completeness: "incomplete", Limitations: []string{}, Details: res,
		})
	}
	return emitOK(cmd, "imported", res)
}

func runCatalogAdd(args []string) int {
	const cmd = "catalog add"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	sourceFlag := fs.String("source", "", "HuggingFace or ModelScope model URL (required)")
	mirrorSourceFlag := fs.String("mirror-source", "", "optional complementary HuggingFace/ModelScope mirror URL")
	noMirrorProbeFlag := fs.Bool("no-mirror-probe", false, "skip automatic ModelScope mirror probing")
	modelFlag := fs.String("model", "", "model family ID (required)")
	artifactIDFlag := fs.String("artifact-id", "", "optional artifact_id override")
	titleFlag := fs.String("title", "", "optional display title")
	engineFlag := fs.String("engine", "llama-cpp", "target engine family (default: llama-cpp)")
	quantizationFlag := fs.String("quantization", "", "quantization label")
	summaryENFlag := fs.String("summary-en", "", "English summary")
	summaryZHFlag := fs.String("summary-zh", "", "Chinese summary")
	tokenEnvFlag := fs.String("token-env", "", "environment variable name holding optional auth token")
	proxyOriginFlag := fs.String("proxy-origin", "", "optional HTTP proxy origin")
	modelsDirFlag := fs.String("models-dir", "", "models directory override")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{noFalse: []string{"no-mirror-probe"}}); !ok {
		return code
	}
	if !flagWasSet(fs, "source") || !flagWasSet(fs, "model") {
		return emitArgumentError(cmd, "--source and --model are required")
	}
	modelsDir := ""
	if flagWasSet(fs, "models-dir") {
		var err error
		if modelsDir, err = evidence.ResolvePath(*modelsDirFlag); err != nil {
			return emitIOFailure(cmd, "")
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := catalog.AddCatalogEntry(ctx, *sourceFlag, *modelFlag, modelsDir, catalog.CatalogAddOptions{
		ArtifactID: *artifactIDFlag, Title: *titleFlag, Engine: *engineFlag, Quantization: *quantizationFlag,
		SummaryEN: *summaryENFlag, SummaryZH: *summaryZHFlag, TokenEnv: *tokenEnvFlag, ProxyOrigin: *proxyOriginFlag,
		MirrorSourceURL: *mirrorSourceFlag, NoMirrorProbe: *noMirrorProbeFlag,
	})
	if err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{ctx: ctx, label: "catalog add failed", successStatus: "added", includeCause: true})
	}
	return emitOK(cmd, "added", res)
}
