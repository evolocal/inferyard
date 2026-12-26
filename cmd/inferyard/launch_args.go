package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const launchHelpText = `Launch or configure a local AI coding client against InferYard's local gateway.

Usage:
  inferyard launch [client] [flags] [-- <client args...>]

Flags:
  -m, --model <id>     Target model ID (defaults to active gateway model)
      --config         Write/update client configuration only; do not launch
      --restore        Disconnect and restore client default configuration (works offline)
      --list           List all registered clients and their status
  -y, --yes            Non-interactive mode (skip prompts)
      --gateway <url>  Explicit local gateway base URL (skip auto-probe)
      --workdir <dir>      Working directory for launched client (defaults to current directory)
      --allow-unsafe-model Override heuristic model security blocks (never overrides confirmed advisories)
      --json               Emit structured JSON output for --list, --config, --restore, and errors
  -h, --help           Show this help text

Examples:
  inferyard launch
  inferyard launch codex
  inferyard launch codex --model qwen3-8b
  inferyard launch codex --config --model qwen3-8b
  inferyard launch codex --restore
  inferyard launch --list
  inferyard launch codex -- --help
`

type launchOptions struct {
	Client           string
	Model            string
	ConfigOnly       bool
	Restore          bool
	List             bool
	Yes              bool
	GatewayURL       string
	WorkDir          string
	AllowUnsafeModel bool
	JSON             bool
	ExtraArgs        []string
}

func parseLaunchArgs(args []string) (launchOptions, bool, error) {
	var opts launchOptions
	before := args
	if sep := slices.Index(args, "--"); sep >= 0 {
		before = args[:sep]
		opts.ExtraArgs = slices.Clone(args[sep+1:])
	}

	strFlags := map[string]*string{
		"--model":   &opts.Model,
		"-m":        &opts.Model,
		"--gateway": &opts.GatewayURL,
		"--workdir": &opts.WorkDir,
	}
	boolFlags := map[string]*bool{
		"--config":             &opts.ConfigOnly,
		"--restore":            &opts.Restore,
		"--list":               &opts.List,
		"--yes":                &opts.Yes,
		"-y":                   &opts.Yes,
		"--allow-unsafe-model": &opts.AllowUnsafeModel,
		"--json":               &opts.JSON,
	}

	for i := 0; i < len(before); i++ {
		arg := before[i]
		if isHelpArg(arg) {
			return launchOptions{}, true, nil
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			name, val, hasEq := strings.Cut(arg, "=")
			if dst, ok := strFlags[name]; ok {
				if !hasEq {
					if i+1 >= len(before) {
						return opts, false, fmt.Errorf("flag %s requires a value", name)
					}
					i++
					val = before[i]
				}
				trimmed := strings.TrimSpace(val)
				if trimmed == "" {
					return opts, false, fmt.Errorf("flag %s requires a non-empty value", name)
				}
				*dst = trimmed
				continue
			}
			if dst, ok := boolFlags[name]; ok {
				if !hasEq {
					*dst = true
					continue
				}
				b, err := strconv.ParseBool(val)
				if err != nil {
					return opts, false, fmt.Errorf("invalid boolean value %q for %s", val, name)
				}
				*dst = b
				continue
			}
			return opts, false, fmt.Errorf("unknown flag: %s", name)
		}

		if opts.Client != "" {
			return opts, false, fmt.Errorf("unexpected positional argument %q (use \"--\" to pass arguments to the client)", arg)
		}
		opts.Client = strings.TrimSpace(arg)
	}

	switch {
	case opts.List && (opts.ConfigOnly || opts.Restore):
		return opts, false, errors.New("--list cannot be combined with --config or --restore")
	case opts.List && opts.Client != "":
		return opts, false, errors.New("--list does not accept a client argument")
	case opts.ConfigOnly && opts.Restore:
		return opts, false, errors.New("--config and --restore are mutually exclusive")
	case opts.Restore && opts.Model != "":
		return opts, false, errors.New("--restore cannot be combined with --model")
	}
	return opts, false, nil
}

func argsRequestJSON(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--json" || a == "--json=true" {
			return true
		}
	}
	return false
}
