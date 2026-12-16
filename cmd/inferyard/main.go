package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/embedded"
)

var (
	version       = ""
	installSource = "release"
)

func init() {
	if strings.TrimSpace(version) == "" {
		version = embedded.ToolVersion()
	}
}

func effectiveVersion() string {
	if v := strings.TrimPrefix(strings.TrimSpace(version), "v"); v != "" {
		return v
	}
	return embedded.ToolVersion()
}

func main() {
	os.Exit(run(os.Args[1:]))
}

var commandHandlers = map[string]func([]string) int{
	"--version":         runVersion,
	"-V":                runVersion,
	"version":           runVersion,
	"--versions":        runVersions,
	"--schema":          runSchema,
	"init":              runInit,
	"bundles":           runBundles,
	"progress":          runProgress,
	"device-check":      runDeviceCheck,
	"memory-check":      runMemoryCheck,
	"catalogue":         runCatalogue,
	"catalog":           runCatalog,
	"config":            runConfig,
	"auth":              runAuth,
	"submit":            runSubmit,
	"feedback":          runFeedback,
	"plan":              runPlan,
	"probe":             runProbe,
	"run":               runExec,
	"resume":            runResume,
	"overhead":          runOverhead,
	"prepare-length":    runPrepareLength,
	"extension":         runExtension,
	"verify":            runVerify,
	"speed-results":     runSpeedResults,
	"report":            runReport,
	"rescore":           runRescore,
	"export":            runExport,
	"public":            runPublic,
	"compare":           runCompare,
	"compare-engines":   runCompareEngines,
	"compare-plan":      runComparePlan,
	"repeat-summary":    runRepeatSummary,
	"filter-candidates": runFilterCandidates,
	"assets":            runAssets,
	"service":           runService,
	"serve":             runServe,
	"model":             runModel,
	"runtime":           runRuntime,
	"engine":            runEngine,
	"engine-fit":        runEngineFit,
	"matrix":            runMatrix,
	"clean":             cmdClean,
	"doctor":            runDoctor,
	"update":            runUpdate,
	"mcp":               runMCP,
	"_internal":         runInternal,
}

func run(args []string) int {
	if len(args) == 0 || isHelpArg(args[0]) || args[0] == "help" {
		printUsage()
		return exitOK
	}
	if handler, ok := commandHandlers[args[0]]; ok {
		return handler(args[1:])
	}
	if name, ok := strings.CutPrefix(args[0], "--schema="); ok {
		return runSchema([]string{name})
	}
	return emitArgumentError(args[0], "unsupported command: "+args[0])
}

func runVersion(_ []string) int {
	v := effectiveVersion()
	info := detectCurrentInstallInfo()
	_, _ = fmt.Fprintf(os.Stdout, "inferyard %s source=%s\n", v, info.ManagedBy)
	return exitOK
}

func runVersions(_ []string) int {
	v := effectiveVersion()
	info := detectCurrentInstallInfo()
	payload := map[string]any{
		"tool_version":              v,
		"source":                    info.ManagedBy,
		"schema_version":            3,
		"supported_schema_versions": []int{3},
		"runtime":                   "go",
		"go_version":                runtime.Version(),
		"os":                        runtime.GOOS,
		"arch":                      runtime.GOARCH,
		"executable_path":           info.ExecutablePath,
		"resolved_path":             info.ResolvedPath,
		"managed_by":                info.ManagedBy,
	}
	if err := writeJSONLine(os.Stdout, payload); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "encode versions: %v\n", err)
		return exitError
	}
	return exitOK
}

func runSchema(args []string) int {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return emitArgumentError("--schema", "expected exactly one schema name")
	}
	raw, err := schemas.RawBytes(strings.TrimSpace(args[0]))
	if err != nil {
		return emitArgumentError("--schema", err.Error())
	}
	if _, err := os.Stdout.Write(raw); err != nil {
		return emitIOError("--schema", err)
	}
	return exitOK
}

func printUsage() {
	_, _ = fmt.Fprintln(os.Stdout, "InferYard CLI (Go core)")
	_, _ = fmt.Fprintln(os.Stdout, "usage: inferyard [--version | --versions | --schema <name> | <command> ...]")
	_, _ = fmt.Fprintln(os.Stdout, "commands: init, bundles, progress, device-check, memory-check, catalogue, catalog, config, auth, submit, feedback, plan, probe, run, resume, overhead, prepare-length, extension, verify, speed-results, report, rescore, export, public, compare, compare-engines, compare-plan, repeat-summary, filter-candidates, assets, service, serve, model, runtime, engine, engine-fit, matrix, clean, doctor, update, mcp")
}
