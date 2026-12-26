package platforms

import (
	"cmp"
	"context"
	"log/slog"
	"path/filepath"
	"strings"

	"inferyard/internal/logging"
	"inferyard/internal/modelguard"
)

func auditGGUFSecurityNoDiskIO(ctx context.Context, origPath, resolved, modelName, tplStr, tplSubj, ollamaManifestPath string) *modelguard.Report {
	pol := modelguard.ActivePolicy()
	var findings []modelguard.Finding
	var tplSHA string
	if strings.TrimSpace(tplStr) != "" {
		rep, err := modelguard.InspectLocalModel(ctx, modelguard.LocalInspectRequest{
			ModelPath:          resolved,
			ModelName:          modelName,
			Format:             "gguf",
			TemplateBytes:      []byte(tplStr),
			TemplateSubject:    tplSubj,
			OllamaManifestPath: ollamaManifestPath,
		}, pol)
		if err != nil {
			logging.Component("platforms").Warn("audit_gguf_security_failed", slog.String("path", resolved), slog.String("error", err.Error()))
		} else {
			tplSHA = rep.TemplateSHA256
			findings = append(findings, rep.Findings...)
		}
	} else {
		id := modelguard.ReadSourceIdentityFromDir(resolved)
		if modelName != "" {
			id.ModelName = modelName
		}
		findings = append(findings, modelguard.MatchAdvisory(id, pol)...)
		if ollamaManifestPath != "" {
			osha, of := modelguard.AuditOllamaManifest(ollamaManifestPath, modelName, "", pol)
			tplSHA = osha
			findings = append(findings, of...)
		}
	}
	if trimmedOrig := strings.TrimSpace(origPath); trimmedOrig != "" && trimmedOrig != resolved {
		origID := modelguard.ReadSourceIdentityFromDir(trimmedOrig)
		if modelName != "" && origID.ModelName == "" {
			origID.ModelName = modelName
		}
		findings = append(findings, modelguard.MatchAdvisory(origID, pol)...)
	}
	if len(findings) == 0 {
		return nil
	}
	rep := buildPlatformsSecurityReport(resolved, modelName, "gguf", tplSHA, findings)
	if rep.Verdict == modelguard.VerdictPass {
		return nil
	}
	return &rep
}

func buildPlatformsSecurityReport(target, modelName, format, tplSHA string, findings []modelguard.Finding) modelguard.Report {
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
		ModelName:      cmp.Or(strings.TrimSpace(modelName), filepath.Base(target)),
		Format:         format,
		TemplateSHA256: tplSHA,
		CanOverride:    verdict != modelguard.VerdictBlock || !hasAdvisoryBlock,
		Findings:       dedup,
	}
}

func markSplitGGUFIncomplete(info map[string]any) {
	info["status"], info["reason"] = "unavailable", "split_gguf_incomplete"
	delete(info, "chat_template_available")
}

func canonicalSymlinkOrigin(origPath, resolved string) string {
	trimmed := strings.TrimSpace(origPath)
	if trimmed == "" {
		return ""
	}
	absOrig, err := filepath.Abs(trimmed)
	if err != nil {
		absOrig = filepath.Clean(trimmed)
	}
	if filepath.Clean(absOrig) == filepath.Clean(resolved) {
		return ""
	}
	return absOrig
}

func withRecommendedOriginalPath(cand, model map[string]any) map[string]any {
	if orig := canonicalSymlinkOrigin(asString(model["original_path"]), asString(cand["model_path"])); orig != "" {
		cand["model_original_path"] = orig
	}
	return cand
}

func applyGGUFTemplateAndSecurity(ctx context.Context, origPath, resolved string, meta, base map[string]any) (string, string) {
	tplStr := asString(meta["tokenizer.chat_template"])
	tplSubj := "tokenizer.chat_template"
	if tplStr == "" {
		tplStr = asString(meta["tokenizer.chat_template.default"])
		tplSubj = "tokenizer.chat_template.default"
	}
	base["status"], base["chat_template_available"] = "available", tplStr != ""
	if orig := canonicalSymlinkOrigin(origPath, resolved); orig != "" {
		base["original_path"] = orig
	}
	if rep := auditGGUFSecurityNoDiskIO(ctx, origPath, resolved, asString(base["name"]), tplStr, tplSubj, ""); rep != nil {
		base["security"] = rep
	}
	return tplStr, tplSubj
}

func extractScannedModelSecurity(info map[string]any) *modelguard.Report {
	if sec, ok := info["security"].(*modelguard.Report); ok && sec != nil {
		return sec
	}
	return nil
}

func auditDirectoryScannedModel(ctx context.Context, dir, dirName string) *modelguard.Report {
	rep, err := modelguard.InspectLocalModel(ctx, modelguard.LocalInspectRequest{
		ModelPath: dir,
		ModelName: dirName,
		Format:    "directory",
	}, modelguard.ActivePolicy())
	if err != nil {
		logging.Component("platforms").Warn("audit_directory_security_failed", slog.String("path", dir), slog.String("error", err.Error()))
		return nil
	}
	if rep.Verdict == modelguard.VerdictPass {
		return nil
	}
	return &rep
}

func scanOllamaCandidates(ctx context.Context, root string, st *modelRootScanState, counted map[string]bool, usage *int64) {
	for _, cand := range DiscoverOllamaModels(ctx, root) {
		res := inspectGGUFFileCtx(ctx, cand.BlobPath, cand.DisplayName)
		info := res.info
		info["name"] = cand.DisplayName
		if rep := auditGGUFSecurityNoDiskIO(ctx, cand.BlobPath, cand.BlobPath, cand.DisplayName, res.chatTemplateRaw, res.chatTemplateSubj, cand.ManifestPath); rep != nil {
			info["security"] = rep
		} else {
			delete(info, "security")
		}
		p := asString(info["path"])
		var files []ggufFileSize
		if sz, ok := strictInt(info["size_bytes"]); ok && sz > 0 {
			files = append(files, ggufFileSize{p, sz})
		}
		if cand.ProjectorPath != "" {
			if fi, ok := isRegFile(cand.ProjectorPath); ok && fi.Size() > 0 {
				pk := safeResolveText(cand.ProjectorPath)
				files = append(files, ggufFileSize{pk, fi.Size()})
				if asString(info["status"]) == "available" {
					info["size_bytes"] = asInt64Default(info["size_bytes"], 0) + fi.Size()
				}
			}
		}
		if !st.seenPaths[p] {
			st.ggufModels = append(st.ggufModels, info)
		}
		st.recordModel(counted, usage, scannedModelFromInfo(info, cand.DisplayName, "gguf"), files)
	}
}
