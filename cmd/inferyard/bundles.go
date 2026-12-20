package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"inferyard/internal/bundles"
)

func runBundles(args []string) int {
	if len(args) == 0 {
		return emitArgumentError("bundles", "expected subcommand: list | verify")
	}
	if isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(os.Stdout, "usage: inferyard bundles <list | verify [bundle_target]>")
		return exitOK
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("bundles list", flag.ContinueOnError)
		if code, ok := parseFlagSet(fs, "bundles list", args[1:]); !ok {
			return code
		}
		if fs.NArg() > 0 {
			return emitArgumentError("bundles list", "unexpected arguments: "+strings.Join(fs.Args(), " "))
		}
		details, err := bundles.List()
		if err != nil {
			return handleContractOrIOError("bundles list", err)
		}
		return emitOK("bundles list", "listed", details)
	case "verify":
		fs := flag.NewFlagSet("bundles verify", flag.ContinueOnError)
		if code, ok := parseFlagSet(fs, "bundles verify", args[1:]); !ok {
			return code
		}
		if fs.NArg() > 1 {
			return emitArgumentError("bundles verify", "expected at most one bundle target path")
		}
		target := ""
		if fs.NArg() == 1 {
			target = fs.Arg(0)
		}
		details, err := bundles.Verify(target)
		if err != nil {
			return handleContractOrIOError("bundles verify", err)
		}
		return emitOK("bundles verify", "verified", details)
	default:
		return emitArgumentError("bundles", "unknown subcommand: "+args[0])
	}
}

func runCatalogue(args []string) int {
	fs := flag.NewFlagSet("catalogue", flag.ContinueOnError)
	kind := fs.String("kind", "", "catalogue kind: methods | metrics | components")
	if code, ok := parseFlagSet(fs, "catalogue", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("catalogue", "unexpected positional arguments")
	}
	if strings.TrimSpace(*kind) == "" {
		return emitArgumentError("catalogue", "--kind is required (methods | metrics | components)")
	}
	details, err := bundles.CatalogueByKind(*kind)
	if err != nil {
		return handleContractOrIOError("catalogue", err)
	}
	return emitOK("catalogue", "listed", details)
}
