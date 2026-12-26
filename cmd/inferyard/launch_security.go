package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/clientconnect"
	"inferyard/internal/config"
	"inferyard/internal/logging"
	"inferyard/internal/modelguard"
	"inferyard/internal/platforms"
)

func enforceLaunchModelSecurity(ctx context.Context, opts launchOptions, deps launchDeps, resolved resolvedGateway, selectedModel string) int {
	candidates := collectLaunchModelCandidates(resolved.Info, selectedModel)
	rep, overridden, err := inspectAgentTargetModels(ctx, candidates, opts.AllowUnsafeModel, deps.environ())
	if err != nil {
		msg := primarySecurityMessage(rep)
		return emitLaunchErr(deps, opts.JSON, exitBlocked, modelguard.ErrorCodeBlocked, msg, map[string]any{
			"model":           selectedModel,
			"gateway_url":     cmp.Or(resolved.Upstream, resolved.Info.BaseURL),
			"security_report": rep.ToMap(),
		})
	}
	if overridden && !opts.JSON {
		_, _ = fmt.Fprintf(deps.stderr, "WARNING: launching with --allow-unsafe-model override for %s\n", selectedModel)
	}
	return -1
}

func collectLaunchModelCandidates(gw clientconnect.GatewayInfo, selectedModel string) []string {
	var out []string
	add := func(s string) {
		t := strings.TrimSpace(s)
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	add(selectedModel)
	for _, r := range gw.Routes {
		if strings.EqualFold(strings.TrimSpace(r.ModelID), strings.TrimSpace(selectedModel)) ||
			strings.EqualFold(strings.TrimSpace(r.UpstreamModel), strings.TrimSpace(selectedModel)) {
			add(r.ModelID)
			add(r.UpstreamModel)
			add(r.DisplayName)
		}
	}
	return out
}

func inspectAgentTargetModels(ctx context.Context, candidates []string, allowUnsafe bool, environ []string) (modelguard.Report, bool, error) {
	pol := modelguard.ActivePolicy()
	var findings []modelguard.Finding
	target := ""
	modelName := ""
	tplSHA := ""
	format := ""

	for _, cand := range candidates {
		if target == "" {
			target = cand
			modelName = cand
		}
		if adv := modelguard.MatchAdvisory(modelguard.SourceIdentity{
			ModelName: cand,
			SourceURL: cand,
		}, pol); len(adv) > 0 {
			findings = append(findings, adv...)
		}
		if info, err := os.Stat(cand); err == nil && (info.IsDir() || info.Mode().IsRegular()) {
			req := modelguard.LocalInspectRequest{ModelPath: cand, ModelName: cand}
			if mp, dn, ok := detectOllamaManifestTarget(cand); ok {
				req.OllamaManifestPath = mp
				req.ModelName = dn
			}
			if rep, rErr := modelguard.InspectLocalModel(ctx, req, pol); rErr == nil {
				findings = append(findings, rep.Findings...)
				if tplSHA == "" {
					tplSHA = rep.TemplateSHA256
				}
				if format == "" {
					format = rep.Format
				}
			}
		}
	}

	for _, root := range resolveOllamaModelsRoots(environ) {
		for _, oc := range platforms.DiscoverAllOllamaManifests(ctx, root) {
			if !matchesAnyOllamaCandidate(oc.DisplayName, candidates) {
				continue
			}
			rep, rErr := modelguard.InspectLocalModel(ctx, modelguard.LocalInspectRequest{
				ModelPath:          oc.BlobPath,
				ModelName:          oc.DisplayName,
				Format:             "gguf",
				OllamaManifestPath: oc.ManifestPath,
			}, pol)
			if rErr == nil {
				findings = append(findings, rep.Findings...)
				if tplSHA == "" {
					tplSHA = rep.TemplateSHA256
				}
				if format == "" {
					format = "ollama"
				}
			}
		}
	}

	rep := buildCLIModelSecurityReport(target, modelName, format, tplSHA, findings)
	if !rep.Blocked() {
		return rep, false, nil
	}
	if rep.HasAdvisoryBlock() || !allowUnsafe {
		return rep, false, errors.New(primarySecurityMessage(rep))
	}
	logging.Component("cli.launch").Warn("agent_model_security_override",
		slog.String("target", rep.Target),
		slog.String("model", rep.ModelName),
		slog.String("verdict", string(rep.Verdict)),
	)
	return rep, true, nil
}

func resolveOllamaModelsRoots(environ []string) []string {
	var roots []string
	add := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !slices.Contains(roots, clean) && platforms.IsOllamaModelsDir(clean) {
			roots = append(roots, clean)
		}
	}
	hasExplicitEnv := false
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if k == "OLLAMA_MODELS" {
			hasExplicitEnv = true
			add(v)
		}
	}
	if !hasExplicitEnv {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			add(filepath.Join(home, ".ollama", "models"))
		}
	}
	return roots
}

func matchesAnyOllamaCandidate(displayName string, candidates []string) bool {
	normDisplay := normalizeOllamaName(displayName)
	for _, c := range candidates {
		normCand := normalizeOllamaName(c)
		if normCand == "" {
			continue
		}
		if normCand == normDisplay ||
			strings.TrimSuffix(normDisplay, ":latest") == normCand ||
			strings.TrimSuffix(normCand, ":latest") == normDisplay {
			return true
		}
	}
	return false
}

func normalizeOllamaName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "registry.ollama.ai/library/")
	s = strings.TrimPrefix(s, "registry.ollama.ai/")
	s = strings.TrimPrefix(s, "library/")
	return s
}

func buildCLIModelSecurityReport(target, modelName, format, tplSHA string, findings []modelguard.Finding) modelguard.Report {
	verdict := modelguard.VerdictPass
	hasAdvisoryBlock := false
	seen := make(map[string]bool, len(findings))
	dedup := make([]modelguard.Finding, 0, len(findings))
	for _, f := range findings {
		key := f.Code + "|" + f.Subject + "|" + f.AdvisoryID
		if seen[key] {
			continue
		}
		seen[key] = true
		dedup = append(dedup, f)
		if f.Severity == modelguard.VerdictBlock {
			verdict = modelguard.VerdictBlock
			if f.AdvisoryID != "" {
				hasAdvisoryBlock = true
			}
		} else if f.Severity == modelguard.VerdictWarn && verdict == modelguard.VerdictPass {
			verdict = modelguard.VerdictWarn
		}
	}
	return modelguard.Report{
		Verdict:        verdict,
		Target:         target,
		ModelName:      cmp.Or(modelName, target),
		Format:         format,
		TemplateSHA256: tplSHA,
		CanOverride:    verdict != modelguard.VerdictBlock || !hasAdvisoryBlock,
		Findings:       dedup,
	}
}

func enforceRunConfigModelSecurity(ctx context.Context, cfgPath string, allowUnsafe bool) (modelguard.Report, bool, error) {
	trimmed := strings.TrimSpace(cfgPath)
	if trimmed == "" {
		return modelguard.Report{}, false, nil
	}
	cfg, err := config.LoadConfig(trimmed)
	if err != nil {
		return modelguard.Report{}, false, nil
	}
	modelSec, _ := cfg["model"].(map[string]any)
	if modelSec == nil {
		return modelguard.Report{}, false, nil
	}
	localPath := cmp.Or(stringField(modelSec, "local_path"), stringField(modelSec, "path"))
	repo := stringField(modelSec, "repo")
	rev := stringField(modelSec, "revision")
	display := stringField(modelSec, "display_name")
	if localPath == "" && repo == "" {
		return modelguard.Report{}, false, nil
	}
	rep, rErr := modelguard.InspectLocalModel(ctx, modelguard.LocalInspectRequest{
		ModelPath:      localPath,
		ModelName:      cmp.Or(display, repo),
		SourceRepo:     repo,
		SourceRevision: rev,
	}, modelguard.ActivePolicy())
	if rErr != nil {
		logging.Component("cli.run").Warn("inspect_run_config_model_failed", slog.String("path", trimmed), slog.String("error", rErr.Error()))
		return rep, false, nil
	}
	if !rep.Blocked() {
		return rep, false, nil
	}
	if rep.HasAdvisoryBlock() || !allowUnsafe {
		return rep, false, errors.New(primarySecurityMessage(rep))
	}
	logging.Component("cli.run").Warn("run_model_security_override", slog.String("config", trimmed), slog.String("model", rep.ModelName))
	return rep, true, nil
}
