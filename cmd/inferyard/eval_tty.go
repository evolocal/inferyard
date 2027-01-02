package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

var evalStdoutIsTTY = func() bool { return isTerminalFile(os.Stdout) }

type evalReportMetric struct {
	PassNum    int64
	PassDen    int64
	HasPass    bool
	SpeedTokS  float64
	SpeedKind  string
	HasSpeed   bool
}

func readEvalReportMetric(reportPath string) evalReportMetric {
	if strings.TrimSpace(reportPath) == "" {
		return evalReportMetric{}
	}
	raw, err := os.ReadFile(reportPath)
	if err != nil {
		return evalReportMetric{}
	}
	var doc struct {
		Runs []struct {
			Dashboard struct {
				Quality struct {
					Numerator   *int64 `json:"numerator"`
					Denominator *int64 `json:"denominator"`
				} `json:"quality"`
				Throughput *struct {
					DecodeTokensPerSecond *float64 `json:"decode_tokens_per_second"`
					OutputTokensPerSecond *float64 `json:"output_tokens_per_second"`
				} `json:"throughput"`
			} `json:"dashboard"`
		} `json:"runs"`
	}
	if json.Unmarshal(raw, &doc) != nil || len(doc.Runs) == 0 {
		return evalReportMetric{}
	}
	dash := doc.Runs[0].Dashboard
	var m evalReportMetric
	if dash.Quality.Numerator != nil && dash.Quality.Denominator != nil && *dash.Quality.Denominator > 0 {
		m.PassNum = *dash.Quality.Numerator
		m.PassDen = *dash.Quality.Denominator
		m.HasPass = true
	}
	if dash.Throughput != nil {
		if dash.Throughput.DecodeTokensPerSecond != nil && *dash.Throughput.DecodeTokensPerSecond > 0 {
			m.SpeedTokS = *dash.Throughput.DecodeTokensPerSecond
			m.SpeedKind = "decode"
			m.HasSpeed = true
		} else if dash.Throughput.OutputTokensPerSecond != nil && *dash.Throughput.OutputTokensPerSecond > 0 {
			m.SpeedTokS = *dash.Throughput.OutputTokensPerSecond
			m.SpeedKind = "output"
			m.HasSpeed = true
		}
	}
	return m
}

func printEvalHuman(w io.Writer, r *evalResult, lims []string) {
	modelLabel := strings.TrimSpace(r.RawURL)
	if repo := strings.TrimSpace(r.Inspect.Repository); repo != "" {
		modelLabel = fmt.Sprintf("%s@%s", repo, evalShortRev(r.Inspect.Revision))
	}
	if r.Selected != nil {
		variant := cmp.Or(r.Selected.Filename, r.Selected.ID)
		if variant != "" {
			modelLabel = fmt.Sprintf("%s (%s)", modelLabel, variant)
		}
	}
	_, _ = fmt.Fprintf(w, "Eval %s\n", cmp.Or(r.Status, "error"))
	if modelLabel != "" {
		_, _ = fmt.Fprintf(w, "  Model:    %s\n", modelLabel)
	}
	eng := evalEngineMap(r.Engine, r.Inspect)
	if fam, _ := eng["family"].(string); fam != "" {
		ver, _ := eng["version"].(string)
		_, _ = fmt.Fprintf(w, "  Engine:   %s%s\n", fam, pick(ver != "", " "+ver, ""))
	} else if engPath, _ := eng["path"].(string); engPath != "" {
		_, _ = fmt.Fprintf(w, "  Engine:   %s\n", engPath)
	}
	if ids := evalSuiteIDs(r.Suites); len(ids) > 0 {
		_, _ = fmt.Fprintf(w, "  Suites:   %s\n", strings.Join(ids, ", "))
		for _, id := range ids {
			m := readEvalReportMetric(r.ReportPaths[id])
			var parts []string
			if m.HasPass {
				pct := float64(m.PassNum) * 100.0 / float64(m.PassDen)
				parts = append(parts, fmt.Sprintf("pass %d/%d (%.1f%%)", m.PassNum, m.PassDen, pct))
			}
			if m.HasSpeed {
				parts = append(parts, fmt.Sprintf("speed %.1f tok/s (%s)", m.SpeedTokS, m.SpeedKind))
			}
			if len(parts) > 0 {
				_, _ = fmt.Fprintf(w, "  Result[%s]: %s\n", id, strings.Join(parts, ", "))
			}
		}
	}
	if r.Reason != "" || r.Message != "" {
		_, _ = fmt.Fprintf(w, "  Detail:   %s\n", evalStatusPhrase(r))
	} else if len(lims) > 0 {
		_, _ = fmt.Fprintf(w, "  Limits:   %s\n", strings.Join(lims, ", "))
	}
	reportKeys := make([]string, 0, len(r.ReportPaths))
	for k, v := range r.ReportPaths {
		if strings.TrimSpace(v) != "" {
			reportKeys = append(reportKeys, k)
		}
	}
	sort.Strings(reportKeys)
	for _, k := range reportKeys {
		_, _ = fmt.Fprintf(w, "  Report[%s]: %s\n", k, r.ReportPaths[k])
	}
	if r.OutDir != "" {
		_, _ = fmt.Fprintf(w, "  Evidence: %s\n", r.OutDir)
	}
	if next := evalNextCommand(r); next != "" {
		_, _ = fmt.Fprintf(w, "  Next:     %s\n", next)
	}
}
