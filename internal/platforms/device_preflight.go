package platforms

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

// ExistingAncestor resolves path via evidence.ResolvePath and walks up until an existing path is found.
func ExistingAncestor(path string) string {
	cand, err := evidence.ResolvePath(path)
	if err != nil || cand == "" {
		cand = path
	}
	for {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
		parent := filepath.Dir(cand)
		if parent == cand {
			return cand
		}
		cand = parent
	}
}

func setModelsDisk(hardware, missing map[string]any, pathText string, free any, errReason string) {
	hardware["models_disk_path"] = pathText
	hardware["models_disk_free_bytes"] = free
	delete(missing, "models_disk_path")
	if errReason == "" {
		delete(missing, "models_disk_free_bytes")
	} else {
		missing["models_disk_free_bytes"] = errReason
	}
}

func attachModelsDisk(
	hardware map[string]any,
	roots []string,
	modelPath string,
	selectedModelPath string,
	diskFn func(string) (any, string),
	devFn func(string) (uint64, bool),
) {
	if _, exists := hardware["models_disk_free_bytes"]; exists {
		return
	}
	sources := asMap(hardware["sources"])
	if sources == nil {
		sources = map[string]any{}
		hardware["sources"] = sources
	}
	sources["models_disk_free_bytes"] = "shutil.disk_usage"
	missing := asMap(hardware["missing"])
	if missing == nil {
		missing = map[string]any{}
		hardware["missing"] = missing
	}

	direct := modelPath
	if direct == "" {
		direct = selectedModelPath
	}
	if direct != "" {
		target := ExistingAncestor(direct)
		free, errReason := diskFn(target)
		setModelsDisk(hardware, missing, target, free, errReason)
		return
	}
	if len(roots) == 0 {
		return
	}

	targets := make([]string, len(roots))
	rootEntries := make([]map[string]any, 0, len(roots))
	devs := map[uint64]bool{}
	anyDevMissing := false
	for i, root := range roots {
		target := ExistingAncestor(root)
		targets[i] = target
		free, errReason := diskFn(target)
		entry := map[string]any{"path": target, "disk_free_bytes": free}
		if errReason != "" {
			entry["missing"] = errReason
		}
		rootEntries = append(rootEntries, entry)
		if dev, ok := devFn(target); ok {
			devs[dev] = true
		} else {
			anyDevMissing = true
		}
	}

	if len(targets) == 1 || (len(devs) == 1 && !anyDevMissing) {
		first := rootEntries[0]
		setModelsDisk(hardware, missing, asString(first["path"]), first["disk_free_bytes"], asString(first["missing"]))
	} else {
		hardware["models_disk_path"] = nil
		hardware["models_disk_free_bytes"] = nil
		hardware["models_disk_roots"] = rootEntries
		missing["models_disk_path"] = "multiple_models_roots_unselected"
		missing["models_disk_free_bytes"] = "multiple_models_roots_unselected"
	}
}

func deviceNextSteps(recommendation map[string]any) []map[string]any {
	selected := asMap(recommendation["selected"])
	reason := recommendation["reason"]
	if selected == nil {
		action := "resolve_blocker"
		if asString(reason) == "no_local_model" {
			action = "provide_local_gguf"
		}
		return []map[string]any{{"action": action, "reason": reason}}
	}
	return []map[string]any{
		{"action": "configure_and_bind_existing_service", "reason": "live_preflight_required"},
		{"action": "probe", "command": []string{"inferyard", "probe", "--config", "CONFIG.toml"}},
	}
}

// InspectDeviceReport builds the device_preflight.v1 JSON document matching device_preflight.py:inspect_device.
func InspectDeviceReport(ctx context.Context, roots []string, modelPath string, diskPath string) (map[string]any, error) {
	return inspectDeviceReportWithHook(ctx, roots, modelPath, diskPath, nil, nil)
}

func inspectDeviceReportWithHook(ctx context.Context, roots []string, modelPath string, diskPath string, onPreliminary func(map[string]any), preScannedModels []map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var pendingInterference *pendingInterferenceSample
	if inspectProcessInterferenceFunc == nil {
		pendingInterference = beginProcessInterferenceSample(ctx, processInterferenceDefaultWindow)
		defer pendingInterference.cancel()
	}

	var (
		models    []map[string]any
		modelsErr error
		wg        sync.WaitGroup
	)
	if preScannedModels != nil {
		models = preScannedModels
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = loadStarterCatalog()
		}()
	} else {
		wg.Add(2)
		go func() {
			defer wg.Done()
			models, modelsErr = DiscoverModels(ctx, roots, modelPath)
		}()
		go func() {
			defer wg.Done()
			_, _ = loadStarterCatalog()
		}()
	}

	hardware, err := HardwareSnapshot(ctx, diskPath)
	wg.Wait()
	if err != nil {
		return nil, err
	}
	if modelsErr != nil {
		return nil, modelsErr
	}
	recommendation := Recommend(hardware, models, false)
	selectedPath := asString(asMap(recommendation["selected"])["model_path"])
	attachModelsDisk(hardware, roots, modelPath, selectedPath, diskFreeWithReason, statDeviceID)
	starterRecommendation := RecommendStarter(hardware, models)

	platformVal := asString(hardware["platform"])
	if platformVal == "" {
		platformVal = PlatformName()
	}
	caps := PlatformCapabilities(platformVal)
	nextSteps := deviceNextSteps(recommendation)
	if onPreliminary != nil && ctx.Err() == nil {
		onPreliminary(map[string]any{
			"kind":                   PreflightKind,
			"hardware":               hardware,
			"models":                 models,
			"recommendation":         recommendation,
			"starter_recommendation": starterRecommendation,
			"process_interference":   nil,
			"model_requests_sent":    0,
			"platform_capabilities":  caps,
			"ready_to_run":           false,
			"next_steps":             nextSteps,
		})
	}
	interfOpts := ProcessInterferenceOptions{
		TotalMemoryBytes:     asInt64Default(hardware["memory_total_bytes"], 0),
		AvailableMemoryBytes: asInt64Default(hardware["memory_available_bytes"], 0),
		LogicalCPUs:          int(asInt64Default(hardware["logical_cpus"], 0)),
	}
	var interference map[string]any
	if pendingInterference != nil {
		interference = pendingInterference.finish(ctx, interfOpts)
	} else {
		interference = inspectProcessInterferenceFunc(ctx, interfOpts)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return map[string]any{
		"kind":                   PreflightKind,
		"hardware":               hardware,
		"models":                 models,
		"recommendation":         recommendation,
		"starter_recommendation": starterRecommendation,
		"process_interference":   interference,
		"model_requests_sent":    0,
		"platform_capabilities":  caps,
		"ready_to_run":           false,
		"next_steps":             nextSteps,
	}, nil
}

func deviceScanInputs(opts InspectDeviceOptions) ([]string, string) {
	var roots []string
	if opts.NoModelsRoots {
		roots = []string{}
	} else if len(opts.ModelsRoots) > 0 {
		roots = append([]string(nil), opts.ModelsRoots...)
	} else {
		roots = []string{"artifacts"}
	}
	diskPath := opts.DiskPath
	if diskPath == "" {
		base := opts.OutDir
		if base == "" {
			base, _ = os.Getwd()
		}
		diskPath = ExistingAncestor(base)
	}
	return roots, diskPath
}

func writePreflightArtifact(outDir string, report map[string]any) error {
	if _, err := os.Lstat(outDir); err == nil {
		return &os.PathError{Op: "mkdir", Path: outDir, Err: os.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(outDir)
	if parent != "" && parent != "." && parent != outDir {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return err
		}
	}
	if err := os.Mkdir(outDir, 0o755); err != nil {
		return err
	}
	raw, err := canonicaljson.MarshalCompact(report)
	if err != nil {
		return err
	}
	target := evidence.JoinRaw(outDir, "device-preflight.json")
	return evidence.AtomicBytes(target, raw)
}

// InspectDevice runs full device-check matching application/device.py:execute.
func InspectDevice(ctx context.Context, opts InspectDeviceOptions) (*DeviceCheckExecution, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.ModelCache != nil {
		ctx = WithGGUFMetaStore(ctx, opts.ModelCache)
	}
	roots, diskPath := deviceScanInputs(opts)
	report, err := inspectDeviceReportWithHook(ctx, roots, opts.ModelPath, diskPath, opts.OnPreliminary, opts.PreScannedModels)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.OutDir != "" {
		if err := writePreflightArtifact(opts.OutDir, report); err != nil {
			return &DeviceCheckExecution{
				ExitCode:     4,
				Status:       "error",
				Completeness: "incomplete",
				Limitations:  []string{"io_error"},
			}, err
		}
	}

	rec := asMap(report["recommendation"])
	models := asMapSlice(report["models"])
	accepted := asString(rec["status"]) == "recommended"
	inspected := len(models) == 0 && len(opts.ModelsRoots) == 0 && opts.ModelPath == ""

	status := "blocked"
	exitCode := 2
	limitations := []string{}
	switch {
	case accepted:
		status = "recommended"
		exitCode = 0
	case inspected:
		status = "inspected"
		exitCode = 0
	default:
		if r := asString(rec["reason"]); r != "" {
			limitations = []string{r}
		}
	}

	return &DeviceCheckExecution{
		ExitCode:     exitCode,
		Status:       status,
		Completeness: "complete",
		EvidenceDir:  opts.OutDir,
		Limitations:  limitations,
		Details:      report,
	}, nil
}

// ValidateDevicePreflightDetails verifies the in-process device_preflight.v1 details map
// directly without marshaling and re-parsing a JSON envelope.
func ValidateDevicePreflightDetails(details map[string]any) error {
	if details == nil {
		return errors.New("missing device preflight details")
	}
	if kind, _ := details["kind"].(string); kind != "device_preflight.v1" {
		return errors.New("unsupported device preflight kind")
	}
	for _, key := range []string{"hardware", "recommendation", "platform_capabilities"} {
		if m, ok := details[key].(map[string]any); !ok || m == nil {
			return fmt.Errorf("invalid device field %s", key)
		}
	}
	switch m := details["models"].(type) {
	case []map[string]any:
		if m == nil {
			return errors.New("invalid device field models")
		}
	case []any:
		if m == nil {
			return errors.New("invalid device field models")
		}
	default:
		return errors.New("invalid device field models")
	}
	for _, optKey := range []string{"starter_recommendation", "process_interference"} {
		if raw, exists := details[optKey]; exists && raw != nil {
			if _, ok := raw.(map[string]any); !ok {
				return fmt.Errorf("invalid device field %s", optKey)
			}
		}
	}
	return nil
}
