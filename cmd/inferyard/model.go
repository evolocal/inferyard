package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"inferyard/internal/provisioning"
)

var (
	validModelKinds = map[string]bool{
		"auto": true, "gguf": true, "ninfer": true, "directory": true,
	}
	validModelMirrors = map[string]bool{
		"huggingface": true, "modelscope": true,
	}
	validPolystrataBackends = map[string]bool{
		"auto": true, "cuda": true, "hip": true, "metal": true,
	}
	validPolystrataModelSources = map[string]bool{
		"auto": true, "huggingface": true, "modelscope": true,
	}
)

func runModel(args []string) int {
	if len(args) == 0 {
		return emitArgumentError("model", "expected subcommand: resolve | acquire | acquire-polystrata")
	}
	if isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(os.Stdout, "usage: inferyard model <resolve | acquire | acquire-polystrata> [options]")
		return exitOK
	}
	switch args[0] {
	case "resolve":
		return runModelResolve(args[1:])
	case "acquire":
		return runModelAcquire(args[1:])
	case "acquire-polystrata":
		return runModelAcquirePolystrata(args[1:])
	default:
		return emitArgumentError("model", "unknown subcommand: "+args[0])
	}
}

func runModelResolve(args []string) int {
	fs := flag.NewFlagSet("model resolve", flag.ContinueOnError)
	sourceFlag := fs.String("source", "", "HF or ModelScope GGUF, .ninfer, or directory URL (required)")
	tokenEnvFlag := fs.String("token-env", "", "environment variable name only")
	kindFlag := fs.String("kind", "auto", "model format to resolve: auto | gguf | ninfer | directory")
	proxyFlag := fs.String("proxy-origin", "", "explicit http(s) proxy origin (scheme://host[:port])")
	timeoutFlag := fs.Float64("timeout-seconds", 30, "positive finite seconds per network operation (default: 30)")
	if code, ok := parseFlagSet(fs, "model resolve", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("model resolve", "unexpected positional arguments")
	}
	if !flagWasSet(fs, "source") {
		return emitArgumentError("model resolve", "--source is required")
	}
	if !validModelKinds[*kindFlag] {
		return emitArgumentError("model resolve", "invalid --kind: "+*kindFlag)
	}
	cfg := provisionedRunConfig{
		label: "model resolve failed", successStatus: "resolved", includeCause: true,
	}
	return runProvisioned("model resolve", cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.ResolveModelURL(ctx, provisioning.ModelResolveOptions{
			URL:         *sourceFlag,
			Kind:        *kindFlag,
			TokenEnv:    explicitFlagString(fs, "token-env", *tokenEnvFlag),
			ProxyOrigin: explicitFlagString(fs, "proxy-origin", *proxyFlag),
			Timeout:     parseTransferTimeout(*timeoutFlag),
		})
	})
}

type modelAcquireFlags struct {
	source, out, mirror, tokenEnv, kind, proxy string
	engineOut                                  string
	engineOutSet                               bool
	resume, progress, withEngine, yes          bool
	timeout                                    float64
}

func parseModelAcquireFlags(args []string) (modelAcquireFlags, int, bool) {
	fs := flag.NewFlagSet("model acquire", flag.ContinueOnError)
	sourceFlag := fs.String("source", "", "pinned HF/ModelScope URL or catalog artifact id (required)")
	outFlag := fs.String("out", "", "new output directory path (required)")
	mirrorFlag := fs.String("mirror", "", "preferred mirror when --source is a catalog artifact id: huggingface | modelscope")
	tokenEnvFlag := fs.String("token-env", "", "environment variable name only")
	kindFlag := fs.String("kind", "auto", "model format to acquire: auto | gguf | ninfer | directory")
	proxyFlag := fs.String("proxy-origin", "", "explicit http(s) proxy origin (scheme://host[:port])")
	resumeFlag := fs.Bool("resume", false, "resume an incomplete .part download when present")
	progressFlag := fs.Bool("progress-stream", false, "emit single-line JSON transfer progress events on stderr")
	timeoutFlag := fs.Float64("timeout-seconds", 1800, "positive finite seconds per network operation (default: 1800)")
	withEngineFlag := fs.Bool("with-engine", false, "check for a compatible engine and install or repair mlx-vlm alongside model download")
	engineOutFlag := fs.String("engine-out", "", "optional destination directory for newly installed engine (used with --with-engine)")
	var yesFlag bool
	fs.BoolVar(&yesFlag, "yes", false, "confirm automatic engine installation or repair without prompting")
	fs.BoolVar(&yesFlag, "y", false, "shorthand for --yes")
	if code, ok := parseFlagSet(fs, "model acquire", args); !ok {
		return modelAcquireFlags{}, code, false
	}
	if fs.NArg() > 0 {
		return modelAcquireFlags{}, emitArgumentError("model acquire", "unexpected positional arguments"), false
	}
	if code, ok := rejectExplicitFalseFlags(fs, "model acquire",
		boolFlagCheck{"resume", resumeFlag},
		boolFlagCheck{"progress-stream", progressFlag},
	); !ok {
		return modelAcquireFlags{}, code, false
	}
	if !flagWasSet(fs, "source") {
		return modelAcquireFlags{}, emitArgumentError("model acquire", "--source is required"), false
	}
	if !flagWasSet(fs, "out") {
		return modelAcquireFlags{}, emitArgumentError("model acquire", "--out is required"), false
	}
	if flagWasSet(fs, "mirror") && !validModelMirrors[*mirrorFlag] {
		return modelAcquireFlags{}, emitArgumentError("model acquire", "invalid --mirror: "+*mirrorFlag), false
	}
	if !validModelKinds[*kindFlag] {
		return modelAcquireFlags{}, emitArgumentError("model acquire", "invalid --kind: "+*kindFlag), false
	}
	return modelAcquireFlags{
		source: *sourceFlag, out: *outFlag, mirror: *mirrorFlag,
		tokenEnv: explicitFlagString(fs, "token-env", *tokenEnvFlag),
		kind:     *kindFlag, proxy: explicitFlagString(fs, "proxy-origin", *proxyFlag),
		engineOut: *engineOutFlag, engineOutSet: flagWasSet(fs, "engine-out"),
		resume: *resumeFlag, progress: *progressFlag, withEngine: *withEngineFlag, yes: yesFlag,
		timeout: *timeoutFlag,
	}, exitOK, true
}

func resolveModelAcquirePaths(parsed modelAcquireFlags) (string, string, error) {
	absOut, err := preserveLinkPath(parsed.out)
	if err != nil {
		return "", "", err
	}
	if !parsed.engineOutSet || strings.TrimSpace(parsed.engineOut) == "" {
		return absOut, "", nil
	}
	absEngineOut, err := preserveLinkPath(parsed.engineOut)
	if err != nil {
		return "", "", err
	}
	return absOut, absEngineOut, nil
}

func runModelAcquire(args []string) int {
	parsed, code, ok := parseModelAcquireFlags(args)
	if !ok {
		return code
	}
	cfg := provisionedRunConfig{
		label: "model acquisition failed", successStatus: "prepared", includeCause: true,
	}
	absOut, absEngineOut, err := resolveModelAcquirePaths(parsed)
	if err != nil {
		return emitProvisioningIOError("model acquire", cfg)
	}
	var progressStream io.Writer
	if parsed.progress {
		progressStream = os.Stderr
	}
	opts := provisioning.ModelAcquireOptions{
		Source:         parsed.source,
		OutDir:         absOut,
		Kind:           parsed.kind,
		Mirror:         parsed.mirror,
		TokenEnv:       parsed.tokenEnv,
		ProxyOrigin:    parsed.proxy,
		Resume:         parsed.resume,
		RequirePinned:  true,
		Timeout:        parseTransferTimeout(parsed.timeout),
		ProgressStream: progressStream,
	}
	return runProvisioned("model acquire", cfg, func(ctx context.Context) (map[string]any, error) {
		if !parsed.withEngine {
			return modelAcquireFn(ctx, opts)
		}
		return acquireModelWithEngine(ctx, opts, absEngineOut, parsed.yes, parsed.progress)
	})
}

func runModelAcquirePolystrata(args []string) int {
	fs := flag.NewFlagSet("model acquire-polystrata", flag.ContinueOnError)
	instFlag := fs.String("installation", "", "PolyStrata installation.json path (required)")
	familyFlag := fs.String("family", "", "PolyStrata model family (required)")
	modelFlag := fs.String("model", "", "PolyStrata model size (required)")
	dataDirFlag := fs.String("data-dir", "", "optional PolyStrata data directory")
	contextFlag := fs.Int("context", 0, "optional context length")
	backendFlag := fs.String("backend", "", "optional backend: auto | cuda | hip | metal")
	modelSourceFlag := fs.String("model-source", "", "optional model source: auto | huggingface | modelscope")
	ggufFlag := fs.String("gguf-path", "", "optional local GGUF file path")
	proxyFlag := fs.String("proxy-origin", "", "explicit http(s) proxy origin (scheme://host[:port])")
	progressFlag := fs.Bool("progress-stream", false, "emit single-line JSON transfer progress events on stderr")
	timeoutFlag := fs.Float64("timeout-seconds", 3600, "positive finite timeout in seconds (default: 3600)")
	if code, ok := parseFlagSet(fs, "model acquire-polystrata", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("model acquire-polystrata", "unexpected positional arguments")
	}
	if code, ok := rejectExplicitFalseFlags(fs, "model acquire-polystrata",
		boolFlagCheck{"progress-stream", progressFlag},
	); !ok {
		return code
	}
	if !flagWasSet(fs, "installation") {
		return emitArgumentError("model acquire-polystrata", "--installation is required")
	}
	if !flagWasSet(fs, "family") {
		return emitArgumentError("model acquire-polystrata", "--family is required")
	}
	if !flagWasSet(fs, "model") {
		return emitArgumentError("model acquire-polystrata", "--model is required")
	}
	if flagWasSet(fs, "backend") && !validPolystrataBackends[*backendFlag] {
		return emitArgumentError("model acquire-polystrata", "invalid --backend: "+*backendFlag)
	}
	if flagWasSet(fs, "model-source") && !validPolystrataModelSources[*modelSourceFlag] {
		return emitArgumentError("model acquire-polystrata", "invalid --model-source: "+*modelSourceFlag)
	}
	cfg := provisionedRunConfig{
		label: "PolyStrata model acquisition failed", successStatus: "acquired",
		includeCause: true, dedupeCause: true,
	}
	absInst, err := preserveLinkPath(*instFlag)
	if err != nil {
		return emitProvisioningIOError("model acquire-polystrata", cfg)
	}
	opts := provisioning.PolystrataModelAcquireOptions{
		InstallationPath: absInst,
		Family:           *familyFlag,
		ModelSize:        *modelFlag,
		Backend:          *backendFlag,
		ModelSource:      *modelSourceFlag,
		ProxyOrigin:      explicitFlagString(fs, "proxy-origin", *proxyFlag),
		Timeout:          parseTransferTimeout(*timeoutFlag),
		Emitter:          progressEmitterIfEnabled(*progressFlag),
	}
	if flagWasSet(fs, "data-dir") {
		if opts.DataDir, err = preserveLinkPath(*dataDirFlag); err != nil {
			return emitProvisioningIOError("model acquire-polystrata", cfg)
		}
	}
	if flagWasSet(fs, "context") {
		v := *contextFlag
		opts.ContextSize = &v
	}
	if flagWasSet(fs, "gguf-path") {
		if opts.GGUFPath, err = preserveLinkPath(*ggufFlag); err != nil {
			return emitProvisioningIOError("model acquire-polystrata", cfg)
		}
	}
	return runProvisioned("model acquire-polystrata", cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.AcquirePolystrataModel(ctx, opts)
	})
}
