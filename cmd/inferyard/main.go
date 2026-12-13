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

func run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage()
		return exitOK
	}
	switch args[0] {
	case "--version", "-V", "version":
		v := effectiveVersion()
		_, _ = fmt.Fprintf(os.Stdout, "inferyard %s source=%s\n", v, installSource)
		return exitOK
	case "--versions":
		v := effectiveVersion()
		payload := map[string]any{
			"tool_version":              v,
			"source":                    installSource,
			"schema_version":            3,
			"supported_schema_versions": []int{3},
			"runtime":                   "go",
			"go_version":                runtime.Version(),
			"os":                        runtime.GOOS,
			"arch":                      runtime.GOARCH,
		}
		if err := writeJSONLine(os.Stdout, payload); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "encode versions: %v\n", err)
			return exitError
		}
		return exitOK
	case "--schema":
		return runSchema(args[1:])
	case "init":
		return runInit(args[1:])
	case "bundles":
		return runBundles(args[1:])
	case "progress":
		return runProgress(args[1:])
	case "device-check":
		return runDeviceCheck(args[1:])
	case "memory-check":
		return runMemoryCheck(args[1:])
	case "catalogue":
		return runCatalogue(args[1:])
	case "catalog":
		return runCatalog(args[1:])
	case "config":
		return runConfig(args[1:])
	case "auth":
		return runAuth(args[1:])
	case "submit":
		return runSubmit(args[1:])
	case "feedback":
		return runFeedback(args[1:])
	case "plan":
		return runPlan(args[1:])
	case "probe":
		return runProbe(args[1:])
	case "run":
		return runExec(args[1:])
	case "resume":
		return runResume(args[1:])
	case "overhead":
		return runOverhead(args[1:])
	case "prepare-length":
		return runPrepareLength(args[1:])
	case "extension":
		return runExtension(args[1:])
	case "verify":
		return runVerify(args[1:])
	case "speed-results":
		return runSpeedResults(args[1:])
	case "report":
		return runReport(args[1:])
	case "rescore":
		return runRescore(args[1:])
	case "export":
		return runExport(args[1:])
	case "public":
		return runPublic(args[1:])
	case "compare":
		return runCompare(args[1:])
	case "compare-engines":
		return runCompareEngines(args[1:])
	case "compare-plan":
		return runComparePlan(args[1:])
	case "repeat-summary":
		return runRepeatSummary(args[1:])
	case "filter-candidates":
		return runFilterCandidates(args[1:])
	case "assets":
		return runAssets(args[1:])
	case "service":
		return runService(args[1:])
	case "serve":
		return runServe(args[1:])
	case "model":
		return runModel(args[1:])
	case "runtime":
		return runRuntime(args[1:])
	case "engine":
		return runEngine(args[1:])
	case "engine-fit":
		return runEngineFit(args[1:])
	case "matrix":
		return runMatrix(args[1:])
	case "mcp":
		return runMCP(args[1:])
	case "_internal":
		return runInternal(args[1:])
	default:
		if strings.HasPrefix(args[0], "--schema=") {
			return runSchema([]string{strings.TrimPrefix(args[0], "--schema=")})
		}
		return emitArgumentError(args[0], "unsupported command: "+args[0])
	}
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
	_, _ = fmt.Fprintln(os.Stdout, "commands: init, bundles, progress, device-check, memory-check, catalogue, catalog, config, auth, submit, feedback, plan, probe, run, resume, overhead, prepare-length, extension, verify, speed-results, report, rescore, export, public, compare, compare-engines, compare-plan, repeat-summary, filter-candidates, assets, service, serve, model, runtime, engine, engine-fit, matrix, mcp")
}
