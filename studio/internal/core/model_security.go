package core

import (
	"cmp"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"inferyard/internal/modelguard"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func CheckCatalogModelSecurity(repoOrURL, modelName string) *inferyard.ModelSecurityReport {
	rawRef := strings.TrimSpace(repoOrURL)
	name := strings.TrimSpace(modelName)
	if rawRef == "" && name == "" {
		return nil
	}
	policy := modelguard.ActivePolicy()
	var findings []modelguard.Finding
	seen := map[string]bool{}
	addMatches := func(id modelguard.SourceIdentity) {
		for _, f := range modelguard.MatchAdvisory(id, policy) {
			k := f.Code + "|" + f.Subject + "|" + f.AdvisoryID
			if !seen[k] {
				seen[k] = true
				findings = append(findings, f)
			}
		}
	}

	addMatches(modelguard.SourceIdentity{SourceURL: rawRef, ModelName: name})
	if rawRef != "" && !strings.Contains(rawRef, "://") && strings.Contains(rawRef, "/") {
		addMatches(modelguard.SourceIdentity{Repo: rawRef, ModelName: name})
	}
	if name != "" && name != rawRef {
		addMatches(modelguard.SourceIdentity{SourceURL: name, ModelName: name})
	}

	checkEntry := func(entry CatalogEntry) {
		var shas []string
		if s := strings.TrimSpace(entry.SHA256); s != "" {
			shas = append(shas, s)
		}
		if u := strings.TrimSpace(entry.URL); u != "" {
			addMatches(modelguard.SourceIdentity{SourceURL: u, ModelName: cmp.Or(name, entry.DisplayName()), FileSHA256s: shas})
		}
		if u := strings.TrimSpace(entry.MirrorURL); u != "" {
			addMatches(modelguard.SourceIdentity{SourceURL: u, ModelName: cmp.Or(name, entry.DisplayName()), FileSHA256s: shas})
		}
		if len(shas) > 0 && strings.TrimSpace(entry.URL) == "" && strings.TrimSpace(entry.MirrorURL) == "" {
			addMatches(modelguard.SourceIdentity{ModelName: cmp.Or(name, entry.DisplayName()), FileSHA256s: shas})
		}
	}

	for _, candidate := range []string{rawRef, name} {
		if candidate == "" {
			continue
		}
		if entry, ok := CatalogEntryByURL(candidate); ok {
			checkEntry(entry)
		}
		if entry, ok := CatalogEntryByID(candidate); ok {
			checkEntry(entry)
		}
	}

	if doc, _ := BundledCatalogData(); doc != nil {
		for _, m := range doc.Models {
			for _, art := range m.Artifacts {
				if !strings.EqualFold(art.ID, rawRef) && !strings.EqualFold(art.ID, name) {
					continue
				}
				var shas []string
				if s := strings.TrimSpace(art.SHA256); s != "" {
					shas = append(shas, s)
				}
				if src := art.Sources.HF; src != nil {
					addMatches(modelguard.SourceIdentity{Platform: "huggingface", Repo: src.Repo, Revision: src.Revision, ModelName: cmp.Or(name, art.ID), FileSHA256s: shas})
				}
				if src := art.Sources.ModelScope; src != nil {
					addMatches(modelguard.SourceIdentity{Platform: "modelscope", Repo: src.Repo, Revision: src.Revision, ModelName: cmp.Or(name, art.ID), FileSHA256s: shas})
				}
			}
		}
	}

	if len(findings) == 0 {
		return nil
	}
	rep := modelguard.Report{
		Verdict:   modelguard.VerdictPass,
		Target:    cmp.Or(rawRef, name),
		ModelName: cmp.Or(name, rawRef),
		Findings:  findings,
	}
	hasAdvisoryBlock := false
	for _, f := range findings {
		if f.Severity == modelguard.VerdictBlock {
			rep.Verdict = modelguard.VerdictBlock
			if f.AdvisoryID != "" {
				hasAdvisoryBlock = true
			}
		} else if f.Severity == modelguard.VerdictWarn && rep.Verdict == modelguard.VerdictPass {
			rep.Verdict = modelguard.VerdictWarn
		}
	}
	rep.CanOverride = rep.Verdict != modelguard.VerdictBlock || !hasAdvisoryBlock
	return &rep
}

func extractSecurityReportFromValue(raw any) (inferyard.ModelSecurityReport, bool) {
	switch v := raw.(type) {
	case map[string]any:
		return modelguard.ReportFromMap(v)
	case modelguard.Report:
		return v, v.Verdict != ""
	case *modelguard.Report:
		if v != nil && v.Verdict != "" {
			return *v, true
		}
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed != "" {
			var rep modelguard.Report
			if json.Unmarshal([]byte(trimmed), &rep) == nil && rep.Verdict != "" {
				return rep, true
			}
		}
	}
	return inferyard.ModelSecurityReport{}, false
}

func extractSecurityReportFromDetails(details map[string]any) (*inferyard.ModelSecurityReport, bool) {
	if len(details) == 0 {
		return nil, false
	}
	if rep, ok := extractSecurityReportFromValue(details["security_report"]); ok {
		return &rep, true
	}
	if rep, ok := modelguard.ReportFromMap(details); ok {
		return &rep, true
	}
	return nil, false
}

func ExtractSecurityReportFromError(err error) (*inferyard.ModelSecurityReport, bool) {
	if err == nil {
		return nil, false
	}
	var apiErr *ApiError
	if errors.As(err, &apiErr) && apiErr != nil {
		if rep, ok := extractSecurityReportFromDetails(apiErr.Details); ok {
			return rep, true
		}
	}
	var prepErr *provisioning.PreparationError
	if errors.As(err, &prepErr) && prepErr != nil {
		if rep, ok := extractSecurityReportFromDetails(prepErr.Details); ok {
			return rep, true
		}
	}
	raw := strings.TrimSpace(err.Error())
	if start := strings.IndexByte(raw, '{'); start >= 0 {
		if end := strings.LastIndexByte(raw, '}'); end > start {
			var rep modelguard.Report
			if json.Unmarshal([]byte(raw[start:end+1]), &rep) == nil && rep.Verdict != "" && len(rep.Findings) > 0 {
				return &rep, true
			}
		}
	}
	return nil, false
}

func IsModelSecurityBlockedError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *ApiError
	if errors.As(err, &apiErr) && apiErr != nil {
		if apiErr.Code == modelguard.ErrorCodeBlocked || slices.Contains(apiErr.Limitations, modelguard.ErrorCodeBlocked) {
			return true
		}
	}
	var prepErr *provisioning.PreparationError
	if errors.As(err, &prepErr) && prepErr != nil && strings.TrimSpace(prepErr.Reason) == modelguard.ErrorCodeBlocked {
		return true
	}
	rep, ok := ExtractSecurityReportFromError(err)
	return ok && rep.Blocked()
}

func preserveModelSecurityError(e *ApiError, limitations []string, details map[string]any) {
	if e == nil {
		return
	}
	rep, hasRep := extractSecurityReportFromDetails(details)
	blocked := e.Code == modelguard.ErrorCodeBlocked || slices.Contains(limitations, modelguard.ErrorCodeBlocked) || (hasRep && rep.Blocked())
	if !blocked && !hasRep {
		return
	}
	if blocked {
		e.Code = modelguard.ErrorCodeBlocked
	}
	if hasRep {
		mapPut(&e.Details, "security_report", any(rep.ToMap()))
	}
	if strings.TrimSpace(e.Message) == "" {
		msg := strings.TrimSpace(mapString(details, "message"))
		if msg == "" && hasRep {
			if f, ok := rep.PrimaryFinding(); ok {
				msg = strings.TrimSpace(f.Title)
			}
		}
		e.Message = cmp.Or(msg, l10n.TR("err.model_security_blocked"))
	}
}

func populateDirectExecutionError(e *ApiError, limitations []string, details map[string]any) {
	populateDirectExecutionErrorWithStderr(e, limitations, details, nil)
}

func registryEntryFromScannedModel(p string, m inferyard.ScannedModel) registryEntry {
	disp := ""
	if trimmed := strings.TrimSpace(m.Name); trimmed != "" && (platforms.IsOllamaBlobPath(m.Path) || platforms.IsOllamaBlobPath(p) || isHFSnapshotPath(m.Path) || isHFSnapshotPath(p)) {
		disp = trimmed
	}
	return registryEntry{
		path: p, rawPath: m.Path, displayName: disp, source: l10n.TR(pickStr(m.Format == "directory", "core.registry.source.model_directory", "core.registry.source.local_model")),
		model: ModelAsset{Name: cmp.Or(disp, filepath.Base(p)), Format: m.Format, SizeBytes: m.SizeBytes, FileType: m.FileType, QuantFormat: m.QuantFormat, BlockCount: m.BlockCount, HeadCountKV: m.HeadCountKV, HeadDim: m.HeadDim, KVElementsPerToken: m.KVElementsPerToken, Architecture: str(m.Architecture), TokenizerPre: m.TokenizerPre, ContextLength: m.ContextLength, Available: m.Available, Reason: str(m.Reason), Security: m.Security},
	}
}

func standaloneServePrepareOptions(req StandaloneStartRequest, mod, eng registryEntry, reservedPort int, serveDir string) (preparation.ServePrepareOptions, *ApiError) {
	opts := preparation.ServePrepareOptions{
		ModelPath: mod.path, ContextSize: int(req.ContextSize), Port: &reservedPort, OutDir: serveDir,
		Formal: req.Formal, SkipWritePlan: true, AllowUnsafeModel: req.AllowUnsafeModel,
		InstallationPath: eng.installation, StrataTune: cloneStrataTuneOverlay(req.StrataTuning),
	}
	if strings.EqualFold(eng.family, "splash") || strings.EqualFold(eng.engine.Family, "splash") {
		opts.PreflightExtraArgs = slices.Clone(req.ExtraArgs)
	}
	if eng.installation == "" {
		if runtime.GOOS == "windows" {
			if eng.receipt == "" {
				return preparation.ServePrepareOptions{}, Err("runtime_receipt_missing")
			}
			opts.RuntimeReceiptPath = eng.receipt
		} else {
			opts.EnginePath = eng.path
		}
	}
	return opts, nil
}
