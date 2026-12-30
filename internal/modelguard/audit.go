package modelguard

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/fileio"
)

func readDirectoryTemplates(dir string) (primary NamedTemplate, secondary []NamedTemplate, warnings []Finding) {
	jinjaPath := filepath.Join(dir, "chat_template.jinja")
	if raw, err := os.ReadFile(jinjaPath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			guardLogger().Warn("read_chat_template_jinja_failed", slog.String("path", jinjaPath), slog.String("error", err.Error()))
		}
	} else if len(bytes.TrimSpace(raw)) > 0 {
		primary = NamedTemplate{Subject: "chat_template.jinja", Data: raw}
	}

	tokPath := filepath.Join(dir, "tokenizer_config.json")
	raw, err := os.ReadFile(tokPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			guardLogger().Warn("read_tokenizer_config_failed", slog.String("path", tokPath), slog.String("error", err.Error()))
		}
		return primary, nil, warnings
	}
	if len(raw) > maxTemplateInspectBytes {
		warnings = append(warnings, Finding{
			Code:     "tokenizer_config_size_limit_exceeded",
			Severity: VerdictWarn,
			Subject:  "tokenizer_config.json",
			Title:    "tokenizer_config.json exceeded inspection size cap",
			Message:  fmt.Sprintf("tokenizer_config.json (%d bytes) exceeded the %d-byte inspection limit and was not parsed.", len(raw), maxTemplateInspectBytes),
			Details:  map[string]any{"bytes": len(raw), "limit_bytes": maxTemplateInspectBytes},
		})
		return primary, nil, warnings
	}
	tpls, err := ExtractTokenizerConfigTemplates(raw)
	if err != nil {
		guardLogger().Warn("parse_tokenizer_config_failed", slog.String("path", tokPath), slog.String("error", err.Error()))
		return primary, nil, warnings
	}
	if len(primary.Data) == 0 && len(tpls) > 0 {
		return tpls[0], tpls[1:], warnings
	}
	return primary, tpls, warnings
}

func ExtractGGUFTemplateFromMetadata(md map[string]any) ([]byte, string) {
	if raw, ok := md["tokenizer.chat_template"].(string); ok && strings.TrimSpace(raw) != "" {
		return []byte(raw), "tokenizer.chat_template"
	}
	if raw, ok := md["tokenizer.chat_template.default"].(string); ok && strings.TrimSpace(raw) != "" {
		return []byte(raw), "tokenizer.chat_template.default"
	}
	return nil, ""
}

func readGGUFTemplate(ctx context.Context, ggufPath string) ([]byte, string) {
	md, err := config.ReadGGUFMetadataContext(ctx, ggufPath, "tokenizer.chat_template", "tokenizer.chat_template.default", "general.name")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, context.Canceled) {
			guardLogger().Warn("read_gguf_metadata_failed", slog.String("path", ggufPath), slog.String("error", err.Error()))
		}
		return nil, ""
	}
	return ExtractGGUFTemplateFromMetadata(md)
}

func inferFamilyHint(modelName, modelPath string, policy Policy) string {
	pol := effectivePolicy(policy)
	if len(pol.TrustedChatTemplates) == 0 {
		return ""
	}
	joined := normalizeFamilyKey(modelName + " " + filepath.Base(modelPath) + " " + filepath.Base(filepath.Dir(modelPath)))
	keys := make([]string, 0, len(pol.TrustedChatTemplates))
	for fam := range pol.TrustedChatTemplates {
		if fam != "" {
			keys = append(keys, fam)
		}
	}
	slices.SortFunc(keys, func(a, b string) int {
		if len(a) != len(b) {
			return cmp.Compare(len(b), len(a))
		}
		return cmp.Compare(a, b)
	})
	for _, fam := range keys {
		if containsFamilyToken(joined, fam) {
			return fam
		}
	}
	return ""
}

func finalizeReport(r Report) Report {
	r.Verdict = VerdictPass
	hasAdvisoryBlock := false
	seen := map[string]bool{}
	dedup := make([]Finding, 0, len(r.Findings))
	for _, f := range r.Findings {
		k := f.Code + "|" + f.Subject + "|" + f.AdvisoryID
		if seen[k] {
			continue
		}
		seen[k] = true
		dedup = append(dedup, f)
		if f.Severity == VerdictBlock {
			r.Verdict = VerdictBlock
			if f.AdvisoryID != "" {
				hasAdvisoryBlock = true
			}
		} else if f.Severity == VerdictWarn && r.Verdict == VerdictPass {
			r.Verdict = VerdictWarn
		}
	}
	r.Findings = dedup
	r.CanOverride = r.Verdict != VerdictBlock || !hasAdvisoryBlock
	return r
}

func AuditGGUF(ctx context.Context, ggufPath string, req LocalInspectRequest, policy Policy) (Report, error) {
	req.ModelPath = ggufPath
	req.Format = "gguf"
	return InspectLocalModel(ctx, req, policy)
}

func AuditDirectory(ctx context.Context, dir string, req LocalInspectRequest, policy Policy) (Report, error) {
	req.ModelPath = dir
	req.Format = "directory"
	return InspectLocalModel(ctx, req, policy)
}

func InspectLocalModel(ctx context.Context, req LocalInspectRequest, policy Policy) (Report, error) {
	pol := effectivePolicy(policy)
	modelPath := ""
	if strings.TrimSpace(req.ModelPath) != "" {
		modelPath = filepath.Clean(strings.TrimSpace(req.ModelPath))
	}
	familyHint := cmp.Or(strings.TrimSpace(req.FamilyHint), inferFamilyHint(req.ModelName, modelPath, pol))
	fallbackName := ""
	if modelPath != "" {
		fallbackName = filepath.Base(modelPath)
	}
	report := Report{
		Verdict:    VerdictPass,
		Target:     modelPath,
		ModelName:  cmp.Or(strings.TrimSpace(req.ModelName), fallbackName),
		Format:     strings.TrimSpace(req.Format),
		FamilyHint: familyHint,
	}

	id := ReadSourceIdentityFromDir(modelPath)
	if req.SourcePlatform != "" {
		id.Platform = req.SourcePlatform
	}
	if req.SourceRepo != "" {
		id.Repo = req.SourceRepo
	}
	if req.SourceRevision != "" {
		id.Revision = req.SourceRevision
	}
	if req.SourceURL != "" {
		id.SourceURL = req.SourceURL
	}
	if req.ModelName != "" {
		id.ModelName = req.ModelName
	}
	if req.SourceSHA256 != "" {
		id.FileSHA256s = append(id.FileSHA256s, req.SourceSHA256)
	}
	if advFindings := MatchAdvisory(id, pol); len(advFindings) > 0 {
		report.Findings = append(report.Findings, advFindings...)
	}

	tplBytes := req.TemplateBytes
	tplSubj := strings.TrimSpace(req.TemplateSubject)
	isDir := modelPath != "" && fileio.IsDir(modelPath)
	if isDir && report.Format == "" {
		report.Format = "directory"
	}
	if !isDir && report.Format == "" && strings.HasSuffix(strings.ToLower(modelPath), ".gguf") {
		report.Format = "gguf"
	}

	var secondaryTemplates []NamedTemplate
	if len(tplBytes) == 0 && !req.TemplatePreloaded && modelPath != "" {
		if isDir {
			primary, extra, dirWarnings := readDirectoryTemplates(modelPath)
			tplBytes, tplSubj = primary.Data, primary.Subject
			secondaryTemplates = extra
			report.Findings = append(report.Findings, dirWarnings...)
		} else if strings.HasSuffix(strings.ToLower(modelPath), ".gguf") || config.HasGGUFMagic(modelPath) {
			tplBytes, tplSubj = readGGUFTemplate(ctx, modelPath)
		}
	}
	if len(tplBytes) > 0 {
		sha, trusted, tf := AuditTemplateBytes(tplBytes, tplSubj, familyHint, pol)
		report.TemplateSHA256 = sha
		report.TemplateTrusted = trusted
		report.Findings = append(report.Findings, tf...)
	}
	for _, extra := range secondaryTemplates {
		_, _, ef := AuditTemplateBytes(extra.Data, extra.Subject, familyHint, pol)
		for _, f := range ef {
			if f.Severity == VerdictBlock || f.Severity == VerdictWarn {
				report.Findings = append(report.Findings, f)
			}
		}
	}

	if isDir {
		report.Findings = append(report.Findings, AuditDirectoryCode(modelPath)...)
	}

	if req.OllamaManifestPath != "" {
		osha, of := AuditOllamaManifest(req.OllamaManifestPath, report.ModelName, familyHint, pol)
		if report.TemplateSHA256 == "" && osha != "" {
			report.TemplateSHA256 = osha
		}
		report.Findings = append(report.Findings, of...)
	}

	return finalizeReport(report), nil
}

func AuditStagedFile(ctx context.Context, req StagedFileRequest, policy Policy) (Report, error) {
	pol := effectivePolicy(policy)
	partPath := filepath.Clean(strings.TrimSpace(req.PartPath))
	relTarget := strings.TrimSpace(req.TargetRelPath)
	if relTarget == "" {
		relTarget = filepath.Base(partPath)
	}
	lowRel := strings.ToLower(filepath.ToSlash(relTarget))
	baseName := path.Base(lowRel)
	familyHint := cmp.Or(strings.TrimSpace(req.FamilyHint), inferFamilyHint(req.ModelName, relTarget, pol))

	report := Report{
		Verdict:    VerdictPass,
		Target:     cmp.Or(strings.TrimSpace(req.SourceRepo), relTarget),
		ModelName:  cmp.Or(strings.TrimSpace(req.ModelName), path.Base(relTarget)),
		FamilyHint: familyHint,
	}

	id := SourceIdentity{
		Platform:  req.SourcePlatform,
		Repo:      req.SourceRepo,
		Revision:  req.SourceRevision,
		SourceURL: req.SourceURL,
		ModelName: report.ModelName,
	}
	if req.FileSHA256 != "" {
		id.FileSHA256s = []string{req.FileSHA256}
	}
	if advFindings := MatchAdvisory(id, pol); len(advFindings) > 0 {
		report.Findings = append(report.Findings, advFindings...)
	}

	switch {
	case strings.HasSuffix(baseName, ".gguf") || config.HasGGUFMagic(partPath):
		report.Format = "gguf"
		tplBytes, tplSubj := readGGUFTemplate(ctx, partPath)
		if len(tplBytes) > 0 {
			sha, trusted, tf := AuditTemplateBytes(tplBytes, tplSubj, familyHint, pol)
			report.TemplateSHA256 = sha
			report.TemplateTrusted = trusted
			report.Findings = append(report.Findings, tf...)
		}
	case baseName == "chat_template.jinja":
		report.Format = "directory"
		raw, err := os.ReadFile(partPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				guardLogger().Warn("read_staged_template_failed", slog.String("path", partPath), slog.String("error", err.Error()))
			}
			return finalizeReport(report), nil
		}
		sha, trusted, tf := AuditTemplateBytes(raw, relTarget, familyHint, pol)
		report.TemplateSHA256 = sha
		report.TemplateTrusted = trusted
		report.Findings = append(report.Findings, tf...)
	case baseName == "tokenizer_config.json":
		report.Format = "directory"
		raw, err := os.ReadFile(partPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				guardLogger().Warn("read_staged_tokenizer_config_failed", slog.String("path", partPath), slog.String("error", err.Error()))
			}
			return finalizeReport(report), nil
		}
		if len(raw) > maxTemplateInspectBytes {
			report.Findings = append(report.Findings, Finding{
				Code:     "tokenizer_config_size_limit_exceeded",
				Severity: VerdictWarn,
				Subject:  relTarget,
				Title:    "tokenizer_config.json exceeded inspection size cap",
				Message:  fmt.Sprintf("%s (%d bytes) exceeded the %d-byte inspection limit and was not parsed.", relTarget, len(raw), maxTemplateInspectBytes),
				Details:  map[string]any{"bytes": len(raw), "limit_bytes": maxTemplateInspectBytes},
			})
		} else {
			tpls, pErr := ExtractTokenizerConfigTemplates(raw)
			if pErr != nil {
				guardLogger().Warn("parse_staged_tokenizer_config_failed", slog.String("path", partPath), slog.String("error", pErr.Error()))
			}
			for i, t := range tpls {
				sha, trusted, tf := AuditTemplateBytes(t.Data, t.Subject, familyHint, pol)
				if i == 0 {
					report.TemplateSHA256 = sha
					report.TemplateTrusted = trusted
					report.Findings = append(report.Findings, tf...)
					continue
				}
				for _, f := range tf {
					if f.Severity == VerdictBlock || f.Severity == VerdictWarn {
						report.Findings = append(report.Findings, f)
					}
				}
			}
		}
	case strings.HasSuffix(baseName, ".py"):
		report.Format = "directory"
		info, err := os.Stat(partPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				guardLogger().Warn("stat_staged_python_failed", slog.String("path", partPath), slog.String("error", err.Error()))
			}
			return finalizeReport(report), nil
		}
		if info.Size() > 0 {
			var (
				raw  []byte
				rErr error
			)
			if info.Size() > maxPythonFileInspectBytes {
				report.Findings = append(report.Findings, Finding{
					Code:     "python_file_size_limit_exceeded",
					Severity: VerdictWarn,
					Subject:  relTarget,
					Title:    "Custom Python file exceeded inspection size cap",
					Message:  fmt.Sprintf("%s (%d bytes) exceeded the %d-byte inspection limit and was only partially audited.", relTarget, info.Size(), maxPythonFileInspectBytes),
					Details:  map[string]any{"file": relTarget, "bytes": info.Size(), "limit_bytes": maxPythonFileInspectBytes},
				})
				raw, rErr = readBoundedFilePrefix(partPath, maxPythonFileInspectBytes)
			} else {
				raw, rErr = os.ReadFile(partPath)
			}
			if rErr != nil {
				if !errors.Is(rErr, os.ErrNotExist) {
					guardLogger().Warn("read_staged_python_failed", slog.String("path", partPath), slog.String("error", rErr.Error()))
				}
				return finalizeReport(report), nil
			}
			report.Findings = append(report.Findings, AuditPythonBytes(raw, relTarget, false)...)
		}
	default:
		if cand, _ := isPickleCandidateName(baseName); cand {
			report.Format = "directory"
			if IsPickleMagicFile(partPath) {
				report.Findings = append(report.Findings, Finding{
					Code:     "unsafe_pickle_weights",
					Severity: VerdictBlock,
					Subject:  relTarget,
					Title:    "Unsafe PyTorch pickle weight file detected",
					Message:  fmt.Sprintf("%s uses Python pickle serialization, which can execute arbitrary code on load. Prefer .safetensors or .gguf weights.", relTarget),
					Details:  map[string]any{"file": relTarget},
				})
			}
		}
	}

	return finalizeReport(report), nil
}
