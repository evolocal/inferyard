package main

import (
	"context"
	"flag"
	"io"
	"os"
	"strings"

	"inferyard/internal/provisioning"
)

var (
	validModelKinds             = map[string]bool{"auto": true, "gguf": true, "ninfer": true, "directory": true}
	validModelMirrors           = map[string]bool{"huggingface": true, "modelscope": true}
	validPolystrataBackends     = map[string]bool{"auto": true, "cuda": true, "hip": true, "metal": true}
	validPolystrataModelSources = map[string]bool{"auto": true, "huggingface": true, "modelscope": true}
)

func runModel(args []string) int {
	return dispatchSubcommand("model", args, "resolve | acquire | acquire-polystrata", map[string]func([]string) int{
		"resolve": runModelResolve, "acquire": runModelAcquire, "acquire-polystrata": runModelAcquirePolystrata,
	})
}

func runModelResolve(args []string) int {
	const cmd = "model resolve"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	sourceFlag := fs.String("source", "", "HF or ModelScope GGUF, .ninfer, or directory URL (required)")
	tokenEnvFlag := fs.String("token-env", "", "environment variable name only")
	kindFlag := fs.String("kind", "auto", "model format to resolve: auto | gguf | ninfer | directory")
	proxyFlag := fs.String("proxy-origin", "", "explicit http(s) proxy origin (scheme://host[:port])")
	timeoutFlag := fs.Float64("timeout-seconds", 30, "positive finite seconds per network operation (default: 30)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"source"}}); !ok {
		return code
	}
	if !validModelKinds[*kindFlag] {
		return emitArgumentError(cmd, "invalid --kind: "+*kindFlag)
	}
	cfg := cmdErrCfg{label: "model resolve failed", successStatus: "resolved", includeCause: true}
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.ResolveModelURL(ctx, provisioning.ModelResolveOptions{
			URL: *sourceFlag, Kind: *kindFlag,
			TokenEnv:    explicitFlagString(fs, "token-env", *tokenEnvFlag),
			ProxyOrigin: explicitFlagString(fs, "proxy-origin", *proxyFlag),
			Timeout:     parseTransferTimeout(*timeoutFlag),
		})
	})
}

func runModelAcquire(args []string) int {
	const cmd = "model acquire"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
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
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"source", "out"}, noFalse: []string{"resume", "progress-stream"}}); !ok {
		return code
	}
	if flagWasSet(fs, "mirror") && !validModelMirrors[*mirrorFlag] {
		return emitArgumentError(cmd, "invalid --mirror: "+*mirrorFlag)
	}
	if !validModelKinds[*kindFlag] {
		return emitArgumentError(cmd, "invalid --kind: "+*kindFlag)
	}
	cfg := cmdErrCfg{label: "model acquisition failed", successStatus: "prepared", includeCause: true}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	absEngineOut := ""
	if flagWasSet(fs, "engine-out") && strings.TrimSpace(*engineOutFlag) != "" {
		if absEngineOut, err = preserveLinkPath(*engineOutFlag); err != nil {
			return emitProvisionedIOError(cmd, cfg)
		}
	}
	var progressStream io.Writer
	if *progressFlag {
		progressStream = os.Stderr
	}
	opts := provisioning.ModelAcquireOptions{
		Source: *sourceFlag, OutDir: absOut, Kind: *kindFlag, Mirror: *mirrorFlag,
		TokenEnv: explicitFlagString(fs, "token-env", *tokenEnvFlag), ProxyOrigin: explicitFlagString(fs, "proxy-origin", *proxyFlag),
		Resume: *resumeFlag, RequirePinned: true, Timeout: parseTransferTimeout(*timeoutFlag), ProgressStream: progressStream,
	}
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		if !*withEngineFlag {
			return modelAcquireFn(ctx, opts)
		}
		return acquireModelWithEngine(ctx, opts, absEngineOut, yesFlag, *progressFlag)
	})
}

func runModelAcquirePolystrata(args []string) int {
	const cmd = "model acquire-polystrata"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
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
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"installation", "family", "model"}, noFalse: []string{"progress-stream"}}); !ok {
		return code
	}
	if flagWasSet(fs, "backend") && !validPolystrataBackends[*backendFlag] {
		return emitArgumentError(cmd, "invalid --backend: "+*backendFlag)
	}
	if flagWasSet(fs, "model-source") && !validPolystrataModelSources[*modelSourceFlag] {
		return emitArgumentError(cmd, "invalid --model-source: "+*modelSourceFlag)
	}
	cfg := cmdErrCfg{label: "PolyStrata model acquisition failed", successStatus: "acquired", includeCause: true, dedupeCause: true}
	absInst, err := preserveLinkPath(*instFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	opts := provisioning.PolystrataModelAcquireOptions{
		InstallationPath: absInst, Family: *familyFlag, ModelSize: *modelFlag, Backend: *backendFlag, ModelSource: *modelSourceFlag,
		ProxyOrigin: explicitFlagString(fs, "proxy-origin", *proxyFlag), Timeout: parseTransferTimeout(*timeoutFlag),
		Emitter: progressEmitterIfEnabled(*progressFlag),
	}
	if flagWasSet(fs, "data-dir") {
		if opts.DataDir, err = preserveLinkPath(*dataDirFlag); err != nil {
			return emitProvisionedIOError(cmd, cfg)
		}
	}
	if flagWasSet(fs, "context") {
		v := *contextFlag
		opts.ContextSize = &v
	}
	if flagWasSet(fs, "gguf-path") {
		if opts.GGUFPath, err = preserveLinkPath(*ggufFlag); err != nil {
			return emitProvisionedIOError(cmd, cfg)
		}
	}
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.AcquirePolystrataModel(ctx, opts)
	})
}
