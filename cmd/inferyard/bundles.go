package main

import (
	"flag"
	"strings"

	"inferyard/internal/bundles"
)

func runBundles(args []string) int {
	return dispatchSubcommand("bundles", args, "list | verify [bundle_target]", map[string]func([]string) int{
		"list": func(a []string) int {
			fs := flag.NewFlagSet("bundles list", flag.ContinueOnError)
			if code, ok := parseFlags(fs, "bundles list", a, flagSpec{}); !ok {
				return code
			}
			details, err := bundles.List()
			if err != nil {
				return emitCmdError("bundles list", err, cmdErrCfg{rawIOStderr: true, unknownBlocked: true})
			}
			return emitOK("bundles list", "listed", details)
		},
		"verify": func(a []string) int {
			fs := flag.NewFlagSet("bundles verify", flag.ContinueOnError)
			if code, ok := parseFlags(fs, "bundles verify", a, flagSpec{maxArgs: 1}); !ok {
				return code
			}
			target := ""
			if fs.NArg() == 1 {
				target = fs.Arg(0)
			}
			details, err := bundles.Verify(target)
			if err != nil {
				return emitCmdError("bundles verify", err, cmdErrCfg{rawIOStderr: true, unknownBlocked: true})
			}
			return emitOK("bundles verify", "verified", details)
		},
	})
}

func runCatalogue(args []string) int {
	fs := flag.NewFlagSet("catalogue", flag.ContinueOnError)
	kind := fs.String("kind", "", "catalogue kind: methods | metrics | components")
	if code, ok := parseFlags(fs, "catalogue", args, flagSpec{}); !ok {
		return code
	}
	if strings.TrimSpace(*kind) == "" {
		return emitArgumentError("catalogue", "--kind is required (methods | metrics | components)")
	}
	details, err := bundles.CatalogueByKind(*kind)
	if err != nil {
		return emitCmdError("catalogue", err, cmdErrCfg{rawIOStderr: true, unknownBlocked: true})
	}
	return emitOK("catalogue", "listed", details)
}
