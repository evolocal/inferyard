package main

import (
	"context"
	"flag"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
)

type configCreateFlags struct {
	profile, workspace, preflight, results, engine, runtimeReceipt, installation string
	model, servedModel, promptCache, reasoningMode                               string
	modelRepo, modelRevision, modelSource                                        string
	contextSize, maxTokens, servicePID, port                                     int
	timeoutSeconds                                                               float64
	bundles, outs                                                                stringSliceFlag
}

func runConfigCreate(args []string) int {
	const cmd = "config create"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	var f configCreateFlags
	fs.StringVar(&f.profile, "profile", "", "optional benchmark profile: context-speed")
	fs.IntVar(&f.contextSize, "context-size", 0, "optional context window size")
	fs.StringVar(&f.workspace, "workspace", "", "optional starter workspace directory")
	fs.StringVar(&f.preflight, "preflight", "", "optional device-preflight.json path")
	fs.Var(&f.bundles, "bundle", "bundle JSON path or registered name (repeatable with matching --out)")
	fs.StringVar(&f.results, "results", "", "results root directory path")
	fs.StringVar(&f.engine, "engine", "", "local llama-server executable path")
	fs.StringVar(&f.runtimeReceipt, "runtime-receipt", "", "prepared Windows runtime receipt path")
	fs.StringVar(&f.installation, "installation", "", "local-engine-installation.v1 JSON or directory path")
	fs.StringVar(&f.model, "model", "", "local model file or directory path")
	fs.StringVar(&f.servedModel, "served-model", "", "optional served model alias")
	fs.IntVar(&f.maxTokens, "max-tokens", 0, "optional generation max_tokens override")
	fs.Float64Var(&f.timeoutSeconds, "timeout-seconds", 0, "optional per-request timeout in seconds")
	fs.StringVar(&f.promptCache, "prompt-cache", "", "llama.cpp only: disabled")
	fs.StringVar(&f.reasoningMode, "reasoning-mode", "", "freeze thinking mode: off | on")
	fs.IntVar(&f.servicePID, "service-pid", 0, "optional running managed service PID to adopt")
	fs.Var(&f.outs, "out", "candidate output directory (repeatable, one per --bundle)")
	fs.IntVar(&f.port, "port", preparation.DefaultServePort, "loopback TCP port (default: 48857)")
	fs.StringVar(&f.modelRepo, "model-repo", "", "repository declaration (default: local, or source record)")
	fs.StringVar(&f.modelRevision, "model-revision", "", "model revision declaration")
	fs.StringVar(&f.modelSource, "model-source", "", "explicit source.json; checked against the selected local file")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	if len(f.bundles) == 0 {
		return emitArgumentError(cmd, "--bundle is required")
	}
	if len(f.outs) == 0 {
		return emitArgumentError(cmd, "--out is required")
	}
	cfg := cmdErrCfg{label: "preparation failed", successStatus: "prepared"}
	enginePath, receiptPath, installPath, code, ok := resolveEngineSourceFlags(fs, cmd, f.engine, f.runtimeReceipt, f.installation, cfg)
	if !ok {
		return code
	}
	if code, ok := validateConfigCreateArgs(fs, &f); !ok {
		return code
	}
	opts, code, ok := buildConfigCreateOptions(fs, &f, enginePath, receiptPath, installPath, cfg)
	if !ok {
		return code
	}
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		return preparation.CreateCandidate(ctx, opts)
	})
}

func validateConfigCreateArgs(fs *flag.FlagSet, f *configCreateFlags) (int, bool) {
	const cmd = "config create"
	set := func(name string) bool { return flagWasSet(fs, name) }
	if set("profile") && f.profile != "context-speed" {
		return emitArgumentError(cmd, "invalid --profile: "+f.profile), false
	}
	if set("prompt-cache") && f.promptCache != "disabled" {
		return emitArgumentError(cmd, "invalid --prompt-cache: "+f.promptCache), false
	}
	if set("reasoning-mode") && f.reasoningMode != "off" && f.reasoningMode != "on" {
		return emitArgumentError(cmd, "invalid --reasoning-mode: "+f.reasoningMode), false
	}
	if len(f.bundles) == 0 || len(f.bundles) != len(f.outs) {
		return emitArgumentError(cmd, "each --bundle requires a matching --out"), false
	}
	isSpeed := set("profile") && f.profile == "context-speed"
	if isSpeed && set("reasoning-mode") && f.reasoningMode == "on" {
		return emitArgumentError(cmd, "context-speed profile requires reasoning off"), false
	}
	local := set("installation") || (!isSpeed && !(set("preflight") || set("workspace")) && set("model"))
	if local {
		if !set("model") || !set("results") {
			return emitArgumentError(cmd, "--installation requires --model and --results"), false
		}
		if set("profile") || set("preflight") || set("model-source") {
			return emitArgumentError(cmd, "local installations do not accept --profile, --preflight or --model-source"), false
		}
		if set("context-size") && (f.contextSize < 1 || f.contextSize > 524288) {
			return emitArgumentError(cmd, "--context-size must be in 1..524288"), false
		}
		if set("max-tokens") && (f.maxTokens < 1 || f.maxTokens > 32768) {
			return emitArgumentError(cmd, "--max-tokens must be in 1..32768"), false
		}
		if set("timeout-seconds") && (math.IsNaN(f.timeoutSeconds) || math.IsInf(f.timeoutSeconds, 0) || f.timeoutSeconds <= 0) {
			return emitArgumentError(cmd, "--timeout-seconds must be positive and finite"), false
		}
		if set("service-pid") && f.servicePID <= 0 {
			return emitArgumentError(cmd, "--service-pid must be positive"), false
		}
	} else {
		if len(f.bundles) != 1 {
			return emitArgumentError(cmd, "multiple --bundle targets require --model and --results"), false
		}
		if set("served-model") || set("max-tokens") || set("timeout-seconds") || set("service-pid") || (!isSpeed && set("model")) {
			return emitArgumentError(cmd, "local model options require --installation"), false
		}
		if set("profile") != (set("context-size") && f.contextSize != 0) {
			return emitArgumentError(cmd, "--profile and --context-size must be provided together"), false
		}
		if set("context-size") && f.contextSize != 65536 && f.contextSize != 131072 && f.contextSize != 262144 {
			return emitArgumentError(cmd, "unsupported context-speed context size"), false
		}
		if !set("workspace") && (!(set("preflight") || (isSpeed && set("model"))) || !set("results")) {
			return emitArgumentError(cmd, "--preflight and --results are required without --workspace"), false
		}
	}
	if f.port < 1 || f.port > 65535 {
		return emitArgumentError(cmd, "invalid port"), false
	}
	if (set("model-repo") && strings.TrimSpace(f.modelRepo) == "") || (set("model-revision") && strings.TrimSpace(f.modelRevision) == "") {
		return emitArgumentError(cmd, "model declaration must be nonempty"), false
	}
	return exitOK, true
}

func buildConfigCreateOptions(
	fs *flag.FlagSet, f *configCreateFlags, enginePath, receiptPath, installPath string, cfg cmdErrCfg,
) (preparation.CreateCandidateOptions, int, bool) {
	const cmd = "config create"
	port := f.port
	opts := preparation.CreateCandidateOptions{
		Engine: enginePath, RuntimeReceipt: receiptPath, Installation: installPath, Profile: f.profile, Port: &port,
	}
	for _, p := range []struct {
		name, raw string
		dst       *string
	}{
		{"workspace", f.workspace, &opts.Workspace}, {"preflight", f.preflight, &opts.Preflight},
		{"results", f.results, &opts.Results}, {"model", f.model, &opts.Model}, {"model-source", f.modelSource, &opts.ModelSourceRecord},
	} {
		if flagWasSet(fs, p.name) {
			v, err := preserveLinkPath(p.raw)
			if err != nil {
				return opts, emitProvisionedIOError(cmd, cfg), false
			}
			*p.dst = v
		}
	}
	if flagWasSet(fs, "context-size") {
		v := f.contextSize
		opts.ContextSize = &v
	}
	if flagWasSet(fs, "max-tokens") {
		v := f.maxTokens
		opts.MaxTokens = &v
	}
	if flagWasSet(fs, "timeout-seconds") {
		v := f.timeoutSeconds
		opts.TimeoutSeconds = &v
	}
	if flagWasSet(fs, "service-pid") {
		v := f.servicePID
		opts.ServicePID = &v
	}
	if flagWasSet(fs, "served-model") {
		opts.ServedModel = f.servedModel
	}
	if flagWasSet(fs, "prompt-cache") {
		opts.PromptCache = f.promptCache
	}
	if flagWasSet(fs, "reasoning-mode") {
		opts.ReasoningMode = f.reasoningMode
	}
	if flagWasSet(fs, "model-repo") {
		opts.ModelRepo = f.modelRepo
	}
	if flagWasSet(fs, "model-revision") {
		opts.ModelRevision = f.modelRevision
	}
	absOuts, err := preserveLinkPaths([]string(f.outs))
	if err != nil {
		return opts, emitProvisionedIOError(cmd, cfg), false
	}
	normBundles := make([]string, len(f.bundles))
	for i, raw := range f.bundles {
		item := raw
		if opts.Workspace != "" {
			item = resolveWorkspaceBundle(opts.Workspace, item)
		}
		if normBundles[i], err = normalizeBundleArg(item); err != nil {
			return opts, emitProvisionedIOError(cmd, cfg), false
		}
	}
	opts.Bundles, opts.Outs, opts.Bundle, opts.Out = normBundles, absOuts, normBundles[0], absOuts[0]
	return opts, exitOK, true
}

func bareBundleName(raw string) (string, bool) {
	if raw == "" || filepath.IsAbs(raw) {
		return "", false
	}
	trimmed := raw
	for strings.HasPrefix(trimmed, "./") || (runtime.GOOS == "windows" && strings.HasPrefix(trimmed, `.\`)) {
		trimmed = trimmed[2:]
	}
	if trimmed == "" || trimmed == "." || trimmed == ".." ||
		strings.ContainsRune(trimmed, '/') || (runtime.GOOS == "windows" && strings.ContainsRune(trimmed, '\\')) ||
		filepath.VolumeName(trimmed) != "" {
		return "", false
	}
	return trimmed, true
}

func resolveWorkspaceBundle(absWS, raw string) string {
	name, ok := bareBundleName(raw)
	if !ok {
		return raw
	}
	cand := evidence.JoinRaw(evidence.JoinRaw(absWS, "bundles"), name+".json")
	idx := strings.LastIndexByte(name, '.')
	if !(idx > 0 && strings.Trim(name[:idx], ".") != "") {
		return cand
	}
	if info, err := os.Stat(cand); err == nil && info.Mode().IsRegular() {
		return cand
	}
	return raw
}

func normalizeBundleArg(raw string) (string, error) {
	if name, ok := bareBundleName(raw); ok {
		if _, err := os.Stat(raw); err != nil {
			return name, nil
		}
	}
	return preserveLinkPath(raw)
}
