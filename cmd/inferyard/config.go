package main

import (
	"context"
	"flag"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
	"inferyard/internal/preparation"
)

func runInit(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	outFlag := fs.String("out", "", "new output workspace directory path (required)")
	var bundleSpecs stringSliceFlag
	fs.Var(&bundleSpecs, "bundle", "registered bundle name or local bundle JSON path (repeatable)")
	if code, ok := parseFlags(fs, "init", args, flagSpec{required: []string{"out"}}); !ok {
		return code
	}
	cfg := cmdErrCfg{label: "preparation failed", successStatus: "prepared"}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError("init", cfg)
	}
	return runProvisioned("init", cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.InitWorkspace(ctx, provisioning.InitWorkspaceOptions{OutDir: absOut, Bundles: []string(bundleSpecs)})
	})
}

func runConfig(args []string) int {
	return dispatchSubcommand("config", args, "assets | create | bind | describe", map[string]func([]string) int{
		"assets": runConfigAssets, "create": runConfigCreate, "bind": runConfigBind, "describe": runConfigDescribe,
	})
}

func runConfigAssets(args []string) int {
	fs := flag.NewFlagSet("config assets", flag.ContinueOnError)
	modelFlag := fs.String("model", "", "local GGUF model file path (required)")
	engineFlag := fs.String("engine", "", "local engine executable path (required)")
	outFlag := fs.String("out", "", "new output assets directory path (required)")
	if code, ok := parseFlags(fs, "config assets", args, flagSpec{required: []string{"model", "engine", "out"}}); !ok {
		return code
	}
	cfg := cmdErrCfg{label: "preparation failed", successStatus: "prepared"}
	absModel, err := preserveLinkPath(*modelFlag)
	if err != nil {
		return emitProvisionedIOError("config assets", cfg)
	}
	absEngine, err := preserveLinkPath(*engineFlag)
	if err != nil {
		return emitProvisionedIOError("config assets", cfg)
	}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError("config assets", cfg)
	}
	return runProvisioned("config assets", cfg, func(ctx context.Context) (map[string]any, error) {
		return provisioning.ExportConfigAssets(ctx, provisioning.ConfigAssetsOptions{ModelPath: absModel, EnginePath: absEngine, OutDir: absOut})
	})
}

func runConfigBind(args []string) int {
	fs := flag.NewFlagSet("config bind", flag.ContinueOnError)
	candidateFlag := fs.String("candidate", "", "unbound candidate.toml path (required)")
	pidFlag := fs.Int("pid", 0, "running service process ID (required)")
	endpointFlag := fs.String("endpoint", "", "loopback service origin URL (required)")
	outFlag := fs.String("out", "", "new output binding directory path (required)")
	if code, ok := parseFlags(fs, "config bind", args, flagSpec{required: []string{"candidate", "pid", "endpoint", "out"}}); !ok {
		return code
	}
	cfg := cmdErrCfg{label: "preparation failed", successStatus: "prepared"}
	if err := config.ValidateEndpoint(*endpointFlag); err != nil {
		return emitCmdError("config bind", err, cfg)
	}
	if *pidFlag <= 0 {
		return emitArgumentError("config bind", "PID must be positive")
	}
	absCandidate, err := preserveLinkPath(*candidateFlag)
	if err != nil {
		return emitProvisionedIOError("config bind", cfg)
	}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError("config bind", cfg)
	}
	opts := preparation.BindServiceOptions{CandidatePath: absCandidate, PID: *pidFlag, Endpoint: *endpointFlag, OutDir: absOut}
	return runProvisioned("config bind", cfg, func(ctx context.Context) (map[string]any, error) {
		return preparation.BindService(ctx, opts)
	})
}

func runConfigDescribe(args []string) int {
	fs := flag.NewFlagSet("config describe", flag.ContinueOnError)
	candidate := fs.String("candidate", "", "frozen local engine candidate config path (required)")
	if code, ok := parseFlags(fs, "config describe", args, flagSpec{}); !ok {
		return code
	}
	if *candidate == "" {
		return emitArgumentError("config describe", "--candidate is required")
	}
	absCandidate, err := evidence.AbsolutePreserveLinks(*candidate)
	if err != nil {
		return emitIOError("config describe", err)
	}
	desc, err := config.DescribeCandidate(context.Background(), absCandidate, config.DescribeOptions{})
	if err != nil {
		return emitCmdError("config describe", err, cmdErrCfg{label: "preparation failed", rawIOStderr: true})
	}
	return emitOK("config describe", "prepared", desc)
}
