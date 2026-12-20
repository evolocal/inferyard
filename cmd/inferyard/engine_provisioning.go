package main

import (
	"context"
	"flag"

	"inferyard/internal/provisioning"
)

var validManagedVenvFamilies = map[string]bool{"mlx-lm": true, "vllm": true, "omlx": true}

func runEngineAcquire(args []string) int {
	const cmd = "engine acquire"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	sourceFlag := fs.String("source", "", "pinned HTTPS engine archive or binary URL (required)")
	outFlag := fs.String("out", "", "new output directory path (required)")
	proxyFlag := fs.String("proxy-origin", "", "explicit http(s) proxy origin (scheme://host[:port])")
	resumeFlag := fs.Bool("resume", false, "resume an incomplete .part download when present")
	progressFlag := fs.Bool("progress-stream", false, "emit single-line JSON transfer progress events on stderr")
	timeoutFlag := fs.Float64("timeout-seconds", 1800, "positive finite seconds per network operation (default: 1800)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"source", "out"}, noFalse: []string{"resume", "progress-stream"}}); !ok {
		return code
	}
	cfg := cmdErrCfg{label: "engine acquisition failed", successStatus: "prepared", includeCause: true}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.AcquireEngine(ctx, provisioning.EngineAcquireOptions{
			Source: *sourceFlag, OutDir: absOut, ProxyOrigin: explicitFlagString(fs, "proxy-origin", *proxyFlag),
			Resume: *resumeFlag, Timeout: parseTransferTimeout(*timeoutFlag), Emitter: progressEmitterIfEnabled(*progressFlag),
		})
	})
}

func runEnginePrepare(args []string) int {
	const cmd = "engine prepare"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	sourceFlag := fs.String("source", "", "pinned HTTPS engine archive or binary URL (required)")
	outFlag := fs.String("out", "", "new output directory path (required)")
	shaFlag := fs.String("expected-sha256", "", "optional lowercase 64-hex SHA-256 digest")
	profileFlag := fs.String("profile", "", "optional pinned Windows runtime profile name")
	var runtimeSources, runtimeSHAs stringSliceFlag
	fs.Var(&runtimeSources, "runtime-source", "optional companion runtime archive URL (repeatable)")
	fs.Var(&runtimeSHAs, "runtime-expected-sha256", "optional SHA-256 for --runtime-source (repeatable)")
	proxyFlag := fs.String("proxy-origin", "", "explicit http(s) proxy origin (scheme://host[:port])")
	resumeFlag := fs.Bool("resume", false, "resume an incomplete .part download when present")
	progressFlag := fs.Bool("progress-stream", false, "emit single-line JSON transfer progress events on stderr")
	timeoutFlag := fs.Float64("timeout-seconds", 1800, "positive finite seconds per network operation (default: 1800)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"source", "out"}, noFalse: []string{"resume", "progress-stream"}}); !ok {
		return code
	}
	cfg := cmdErrCfg{label: "engine preparation failed", successStatus: "prepared", includeCause: true}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	cleanedSHAs := make([]string, len(runtimeSHAs))
	for i, s := range runtimeSHAs {
		if s == "" {
			cleanedSHAs[i] = " "
		} else {
			cleanedSHAs[i] = s
		}
	}
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.PrepareEngine(ctx, provisioning.EnginePrepareOptions{
			Source: *sourceFlag, OutDir: absOut, ExpectedSHA256: explicitFlagString(fs, "expected-sha256", *shaFlag),
			Profile: explicitFlagString(fs, "profile", *profileFlag), RuntimeURLs: []string(runtimeSources),
			RuntimeExpectedSHA256: cleanedSHAs, ProxyOrigin: explicitFlagString(fs, "proxy-origin", *proxyFlag),
			Resume: *resumeFlag, Timeout: parseTransferTimeout(*timeoutFlag), Emitter: progressEmitterIfEnabled(*progressFlag),
		})
	})
}

func runEnginePrepareVenv(args []string) int {
	const cmd = "engine prepare-venv"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	familyFlag := fs.String("family", "", "managed venv engine family: mlx-lm | vllm | omlx (required)")
	outFlag := fs.String("out", "", "managed venv output directory path (required)")
	var packages, wheelURLs stringSliceFlag
	fs.Var(&packages, "package", "package requirement passed to uv pip install (repeatable)")
	fs.Var(&wheelURLs, "wheel-url", "wheel URL or local wheel path passed to uv pip install (repeatable)")
	pythonFlag := fs.String("python", "3.12", "Python version or interpreter passed to uv venv (default: 3.12)")
	versionFlag := fs.String("version", "", "optional explicit version fallback recorded in the managed engine receipt")
	releaseIDFlag := fs.String("release-id", "", "optional catalog release identifier recorded in the managed engine receipt")
	buildIDFlag := fs.String("build-id", "", "optional catalog build identifier recorded in the managed engine receipt")
	upgradeFlag := fs.Bool("upgrade", false, "upgrade an existing managed venv engine directory in place")
	proxyFlag := fs.String("proxy-origin", "", "explicit http(s) proxy origin (scheme://host[:port])")
	progressFlag := fs.Bool("progress-stream", false, "emit single-line JSON installation progress events on stderr")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"family", "out"}, noFalse: []string{"upgrade", "progress-stream"}}); !ok {
		return code
	}
	if !validManagedVenvFamilies[*familyFlag] {
		return emitArgumentError(cmd, "invalid --family: "+*familyFlag)
	}
	cfg := cmdErrCfg{label: "engine venv preparation failed", successStatus: "prepared", includeCause: true, catchOSError: true}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.PrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
			OutDir: absOut, Family: *familyFlag, Packages: []string(packages), WheelURLs: []string(wheelURLs),
			Python: *pythonFlag, Version: *versionFlag, ReleaseID: *releaseIDFlag, BuildID: *buildIDFlag,
			ProxyOrigin: *proxyFlag, Upgrade: *upgradeFlag, Emitter: progressEmitterIfEnabled(*progressFlag),
		})
	})
}

func runEnginePrepareStrata(args []string) int {
	const cmd = "engine prepare-strata"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	outFlag := fs.String("out", "", "Strata installation output directory path (required)")
	dataDirFlag := fs.String("data-dir", "", "optional Strata data directory")
	terminalFlag := fs.String("terminal", "", "Strata Terminal archive URL or local path")
	shaFlag := fs.String("expected-sha256", "", "optional lowercase 64-hex SHA-256 digest")
	feedFlag := fs.String("feed", "", "signed Strata release feed folder URL")
	releaseVerFlag := fs.String("release-version", "", "Strata release tag the Terminal belongs to")
	skipEngineFlag := fs.Bool("skip-engine", false, "install only the Terminal without the q4_lite engine component")
	proxyFlag := fs.String("proxy-origin", "", "explicit http(s) proxy origin (scheme://host[:port])")
	resumeFlag := fs.Bool("resume", false, "reuse an extracted Terminal that matches the expected checksum")
	progressFlag := fs.Bool("progress-stream", false, "emit single-line JSON transfer progress events on stderr")
	timeoutFlag := fs.Float64("timeout-seconds", 3600, "positive finite timeout in seconds (default: 3600)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"out"}, noFalse: []string{"skip-engine", "resume", "progress-stream"}}); !ok {
		return code
	}
	cfg := cmdErrCfg{label: "Strata preparation failed", successStatus: "prepared", includeCause: true, dedupeCause: true}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	opts := provisioning.StrataPrepareOptions{
		OutDir: absOut, TerminalSource: *terminalFlag, ExpectedSHA256: explicitFlagString(fs, "expected-sha256", *shaFlag),
		FeedURL: *feedFlag, ReleaseVersion: *releaseVerFlag, SkipEngine: *skipEngineFlag, Resume: *resumeFlag,
		ProxyOrigin: explicitFlagString(fs, "proxy-origin", *proxyFlag), Timeout: parseTransferTimeout(*timeoutFlag),
		Emitter: progressEmitterIfEnabled(*progressFlag),
	}
	if flagWasSet(fs, "data-dir") {
		if opts.DataDir, err = preserveLinkPath(*dataDirFlag); err != nil {
			return emitProvisionedIOError(cmd, cfg)
		}
	}
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.PrepareStrata(ctx, opts)
	})
}

func runEnginePreparePolystrata(args []string) int {
	const cmd = "engine prepare-polystrata"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	outFlag := fs.String("out", "", "PolyStrata installation output directory path (required)")
	familyFlag := fs.String("family", "", "optional PolyStrata model family")
	dataDirFlag := fs.String("data-dir", "", "optional PolyStrata data directory")
	modelFlag := fs.String("model", "", "optional PolyStrata model size")
	contextFlag := fs.Int("context", 0, "optional context length")
	backendFlag := fs.String("backend", "", "optional backend: auto | cuda | hip | metal")
	modelSourceFlag := fs.String("model-source", "", "optional model source: auto | huggingface | modelscope")
	ggufFlag := fs.String("gguf-path", "", "optional local GGUF file path")
	pythonFlag := fs.String("python", "", "explicit Python 3.10-3.13 executable for PolyStrata .venv")
	sourceFlag := fs.String("source", "", "optional PolyStrata runtime archive URL or local path")
	shaFlag := fs.String("expected-sha256", "", "optional lowercase 64-hex SHA-256 digest")
	engineOnlyFlag := fs.Bool("engine-only", false, "install or upgrade only PolyStrata runtime, .venv, and prebuilt strata-poly")
	prebuiltFlag := fs.String("prebuilt-source", "", "prebuilt strata-poly archive URL or local path for --engine-only")
	prebuiltSHAFlag := fs.String("prebuilt-expected-sha256", "", "optional SHA-256 digest for --prebuilt-source")
	proxyFlag := fs.String("proxy-origin", "", "explicit http(s) proxy origin (scheme://host[:port])")
	resumeFlag := fs.Bool("resume", false, "resume an incomplete PolyStrata setup or runtime download when present")
	progressFlag := fs.Bool("progress-stream", false, "emit single-line JSON transfer progress events on stderr")
	timeoutFlag := fs.Float64("timeout-seconds", 3600, "positive finite timeout in seconds (default: 3600)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"out"}, noFalse: []string{"engine-only", "resume", "progress-stream"}}); !ok {
		return code
	}
	if flagWasSet(fs, "backend") && !validPolystrataBackends[*backendFlag] {
		return emitArgumentError(cmd, "invalid --backend: "+*backendFlag)
	}
	if flagWasSet(fs, "model-source") && !validPolystrataModelSources[*modelSourceFlag] {
		return emitArgumentError(cmd, "invalid --model-source: "+*modelSourceFlag)
	}
	cfg := cmdErrCfg{label: "PolyStrata preparation failed", successStatus: "prepared", includeCause: true, dedupeCause: true}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	opts := provisioning.PolystrataPrepareOptions{
		OutDir: absOut, Family: *familyFlag, ModelSize: *modelFlag, Backend: *backendFlag, ModelSource: *modelSourceFlag,
		Source: *sourceFlag, ExpectedSHA256: explicitFlagString(fs, "expected-sha256", *shaFlag), Python: *pythonFlag,
		EngineOnly: *engineOnlyFlag, Resume: *resumeFlag, PrebuiltSource: *prebuiltFlag,
		PrebuiltExpectedSHA256: explicitFlagString(fs, "prebuilt-expected-sha256", *prebuiltSHAFlag),
		ProxyOrigin:            explicitFlagString(fs, "proxy-origin", *proxyFlag),
		Timeout:                parseTransferTimeout(*timeoutFlag), Emitter: progressEmitterIfEnabled(*progressFlag),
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
		return provisioning.PreparePolystrata(ctx, opts)
	})
}
