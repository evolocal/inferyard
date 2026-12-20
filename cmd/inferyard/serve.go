package main

import (
	"context"
	"flag"

	"inferyard/internal/preparation"
)

func runServe(args []string) int {
	return dispatchSubcommand("serve", args, "prepare", map[string]func([]string) int{"prepare": runServePrepare})
}

func resolveEngineSourceFlags(fs *flag.FlagSet, cmd, engineVal, receiptVal, installVal string, cfg cmdErrCfg) (string, string, string, int, bool) {
	hasE, hasR, hasI := flagWasSet(fs, "engine"), flagWasSet(fs, "runtime-receipt"), flagWasSet(fs, "installation")
	n := 0
	for _, b := range []bool{hasE, hasR, hasI} {
		if b {
			n++
		}
	}
	if n == 0 {
		return "", "", "", emitArgumentError(cmd, "one of the arguments --engine --runtime-receipt --installation is required"), false
	}
	if n > 1 {
		return "", "", "", emitArgumentError(cmd, "arguments --engine, --runtime-receipt, and --installation are mutually exclusive"), false
	}
	var ep, rp, ip string
	var err error
	if hasE {
		if ep, err = preserveLinkPath(engineVal); err != nil {
			return "", "", "", emitProvisionedIOError(cmd, cfg), false
		}
	}
	if hasR {
		if rp, err = preserveLinkPath(receiptVal); err != nil {
			return "", "", "", emitProvisionedIOError(cmd, cfg), false
		}
	}
	if hasI {
		if ip, err = preserveLinkPath(installVal); err != nil {
			return "", "", "", emitProvisionedIOError(cmd, cfg), false
		}
	}
	return ep, rp, ip, exitOK, true
}

func runServePrepare(args []string) int {
	const cmd = "serve prepare"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	modelFlag := fs.String("model", "", "local model file or directory path (required)")
	engineFlag := fs.String("engine", "", "local llama-server or ninfer executable path")
	receiptFlag := fs.String("runtime-receipt", "", "prepared Windows runtime receipt path")
	installFlag := fs.String("installation", "", "local-engine-installation.v1 JSON or directory path")
	contextFlag := fs.Int("context-size", 0, "requested context window size (required)")
	portFlag := fs.Int("port", preparation.DefaultServePort, "loopback TCP port (default: 48857)")
	outFlag := fs.String("out", "", "output directory for serve-plan.json (required)")
	fs.Bool("json", false, "emit JSON result (default)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"model", "context-size", "out"}, noFalse: []string{"json"}}); !ok {
		return code
	}
	cfg := cmdErrCfg{label: "preparation failed", successStatus: "prepared"}
	ep, rp, ip, code, ok := resolveEngineSourceFlags(fs, cmd, *engineFlag, *receiptFlag, *installFlag, cfg)
	if !ok {
		return code
	}
	if *contextFlag <= 0 {
		return emitArgumentError(cmd, "--context-size must be positive")
	}
	if *portFlag < 1 || *portFlag > 65535 {
		return emitArgumentError(cmd, "invalid port")
	}
	absModel, err := preserveLinkPath(*modelFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	absOut, err := preserveLinkPath(*outFlag)
	if err != nil {
		return emitProvisionedIOError(cmd, cfg)
	}
	port := *portFlag
	return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) {
		return preparation.PrepareServePlan(ctx, preparation.ServePrepareOptions{
			ModelPath: absModel, ContextSize: *contextFlag, Port: &port, OutDir: absOut,
			InstallationPath: ip, EnginePath: ep, RuntimeReceiptPath: rp,
		})
	})
}
