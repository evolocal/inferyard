package main

import (
	"fmt"
	"io"
	"strings"
)

type optRule struct {
	name, alias, typ, mods, enum, def string
}

type cmdHelpMeta struct {
	usage   string
	summary string
}

var commandHelpMeta = map[string]cmdHelpMeta{
	"eval": {
		usage:   "inferyard eval [<url>] [options]",
		summary: "Inspect, acquire, and benchmark a model from a URL or local path in one step.",
	},
	"bundles verify": {
		usage:   "inferyard bundles verify [<bundle_target>]",
		summary: "Verify embedded or target benchmark bundle integrity.",
	},
	"auth login": {
		usage:   "inferyard auth login [options]",
		summary: "Sign in to Evolocal community via GitHub OAuth (supports --no-browser and --port for headless/SSH hosts).",
	},
	"submit": {
		usage:   "inferyard submit --run <dir> [options]",
		summary: "Preview (--dry-run) or submit a sealed benchmark run to Evolocal community.",
	},
}

func printRootHelp(w io.Writer) {
	_, _ = fmt.Fprintln(w, `InferYard CLI (Go core)
usage: inferyard [--version | --versions | --schema <name> | <command> ...]

Quick start:
  eval              Inspect, acquire, and benchmark a model URL in one step
  device-check      Inspect local CPU/GPU/memory and check model fit
  catalog recommend Recommend models for this machine from the catalog
  launch            Launch coding agents against a local model service
  doctor            Diagnose local CLI, Studio, engine, and environment issues

Models & engines:
  model, engine, runtime, catalog, catalogue, bundles, assets, serve, service, ext

Benchmarks & tuning:
  tune, agent-bench, init, config, probe, plan, run, resume, verify, progress, report, compare, compare-engines, compare-plan, matrix, memory-check

Community & maintenance:
  auth, submit, feedback, clean, update, mcp

Run 'inferyard <command> --help' for command-specific options.`)
}

func printCommandHelp(w io.Writer, cmd string, rules []optRule) {
	meta := commandHelpMeta[cmd]
	usage := meta.usage
	if usage == "" {
		if len(rules) > 0 {
			usage = fmt.Sprintf("inferyard %s [options]", cmd)
		} else {
			usage = fmt.Sprintf("inferyard %s", cmd)
		}
	}
	_, _ = fmt.Fprintf(w, "usage: %s\n", usage)
	if meta.summary != "" {
		_, _ = fmt.Fprintf(w, "\n%s\n", meta.summary)
	}
	if len(rules) == 0 {
		return
	}
	type row struct {
		left  string
		right string
	}
	rows := make([]row, 0, len(rules))
	maxLeft := 0
	for _, r := range rules {
		left := formatOptRuleFlag(r)
		if len(left) > maxLeft {
			maxLeft = len(left)
		}
		rows = append(rows, row{left: left, right: formatOptRuleMeta(r)})
	}
	_, _ = fmt.Fprintln(w, "\nOptions:")
	for _, item := range rows {
		if item.right == "" {
			_, _ = fmt.Fprintf(w, "  %s\n", item.left)
		} else {
			_, _ = fmt.Fprintf(w, "  %-*s  %s\n", maxLeft, item.left, item.right)
		}
	}
}

func formatOptRuleFlag(r optRule) string {
	var b strings.Builder
	if r.alias != "" {
		if len(r.alias) == 1 {
			b.WriteString("-")
			b.WriteString(r.alias)
			b.WriteString(", --")
			b.WriteString(r.name)
		} else {
			b.WriteString("--")
			b.WriteString(r.name)
			b.WriteString(", --")
			b.WriteString(r.alias)
		}
	} else {
		b.WriteString("--")
		b.WriteString(r.name)
	}
	switch r.typ {
	case "b":
	case "i":
		b.WriteString(" <int>")
	case "f":
		b.WriteString(" <float>")
	case "ss", "is":
		b.WriteString(" <repeatable>")
	default:
		b.WriteString(" <string>")
	}
	return b.String()
}

func formatOptRuleMeta(r optRule) string {
	var parts []string
	if strings.ContainsAny(r.mods, "!%") {
		parts = append(parts, "[required]")
	}
	if r.enum != "" {
		parts = append(parts, "{"+r.enum+"}")
	}
	if r.def != "" && (r.typ != "b" || r.def == "true") {
		parts = append(parts, "(default: "+r.def+")")
	}
	return strings.Join(parts, " ")
}
