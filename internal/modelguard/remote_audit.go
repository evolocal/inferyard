package modelguard

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
)

type RemoteFileEntry struct {
	RelPath string `json:"rel_path"`
	Size    int64  `json:"size,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

type RemoteAuditInput struct {
	Platform   string            `json:"platform"`
	Repo       string            `json:"repo"`
	Revision   string            `json:"revision"`
	SourceURL  string            `json:"source_url"`
	ModelName  string            `json:"model_name,omitempty"`
	FamilyHint string            `json:"family_hint,omitempty"`
	Kind       string            `json:"kind,omitempty"`
	Files      []RemoteFileEntry `json:"files,omitempty"`
	TextFiles  map[string][]byte `json:"-"`
}

func AuditRemoteModel(in RemoteAuditInput, policy Policy) Report {
	pol := effectivePolicy(policy)
	repoClean := strings.Trim(strings.TrimSpace(in.Repo), "/")
	repoBase := ""
	if repoClean != "" {
		repoBase = path.Base(repoClean)
	}
	report := Report{
		Verdict:    VerdictPass,
		Target:     cmp.Or(strings.TrimSpace(in.Repo), strings.TrimSpace(in.SourceURL), strings.TrimSpace(in.ModelName)),
		ModelName:  cmp.Or(strings.TrimSpace(in.ModelName), repoBase),
		Format:     strings.TrimSpace(in.Kind),
		FamilyHint: cmp.Or(strings.TrimSpace(in.FamilyHint), inferFamilyHint(in.ModelName, in.Repo, pol)),
	}

	files := slices.Clone(in.Files)
	slices.SortFunc(files, func(a, b RemoteFileEntry) int {
		return strings.Compare(normalizeRelPath(a.RelPath), normalizeRelPath(b.RelPath))
	})

	fileSHAs := make([]string, 0, len(files))
	hasSafetensors := false
	for _, f := range files {
		if sha := strings.TrimSpace(f.SHA256); sha != "" {
			fileSHAs = append(fileSHAs, sha)
		}
		if strings.HasSuffix(baseNameLower(f.RelPath), ".safetensors") {
			hasSafetensors = true
		}
	}

	id := SourceIdentity{
		Platform:    in.Platform,
		Repo:        in.Repo,
		Revision:    in.Revision,
		SourceURL:   in.SourceURL,
		ModelName:   in.ModelName,
		FileSHA256s: fileSHAs,
	}
	report.Findings = append(report.Findings, MatchAdvisory(id, pol)...)
	report.Findings = append(report.Findings, auditRemotePickles(files, hasSafetensors)...)

	keys := make([]string, 0, len(in.TextFiles))
	for k := range in.TextFiles {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	hasAutoMap := detectRemoteAutoMap(in.TextFiles, keys)

	havePrimary := false
	for _, k := range keys {
		if baseNameLower(k) != "chat_template.jinja" {
			continue
		}
		raw := in.TextFiles[k]
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		sha, trusted, tf := AuditTemplateBytes(raw, normalizeRelPath(k), report.FamilyHint, pol)
		if !havePrimary {
			report.TemplateSHA256 = sha
			report.TemplateTrusted = trusted
			report.Findings = append(report.Findings, tf...)
			havePrimary = true
			continue
		}
		for _, f := range tf {
			if f.Severity == VerdictBlock || f.Severity == VerdictWarn {
				report.Findings = append(report.Findings, f)
			}
		}
	}

	var (
		pyFiles          []string
		seenPy           = map[string]bool{}
		maliciousPyFound bool
	)
	for _, f := range files {
		rel := normalizeRelPath(f.RelPath)
		if rel != "" && strings.HasSuffix(baseNameLower(rel), ".py") && !seenPy[rel] {
			seenPy[rel] = true
			pyFiles = append(pyFiles, rel)
		}
	}
	for _, k := range keys {
		base := baseNameLower(k)
		if base == "chat_template.jinja" {
			continue
		}
		raw := in.TextFiles[k]
		rel := normalizeRelPath(k)
		switch {
		case base == "tokenizer_config.json":
			if len(raw) > maxTemplateInspectBytes {
				report.Findings = append(report.Findings, Finding{
					Code:     "tokenizer_config_size_limit_exceeded",
					Severity: VerdictWarn,
					Subject:  rel,
					Title:    "tokenizer_config.json exceeded inspection size cap",
					Message:  fmt.Sprintf("%s (%d bytes) exceeded the %d-byte inspection limit and was not parsed.", rel, len(raw), maxTemplateInspectBytes),
					Details:  map[string]any{"bytes": len(raw), "limit_bytes": maxTemplateInspectBytes},
				})
				continue
			}
			tpls, err := ExtractTokenizerConfigTemplates(raw)
			if err != nil {
				guardLogger().Warn("parse_remote_tokenizer_config_failed", slog.String("path", rel), slog.String("error", err.Error()))
				continue
			}
			for _, t := range tpls {
				sha, trusted, tf := AuditTemplateBytes(t.Data, t.Subject, report.FamilyHint, pol)
				if !havePrimary {
					report.TemplateSHA256 = sha
					report.TemplateTrusted = trusted
					report.Findings = append(report.Findings, tf...)
					havePrimary = true
					continue
				}
				for _, f := range tf {
					if f.Severity == VerdictBlock || f.Severity == VerdictWarn {
						report.Findings = append(report.Findings, f)
					}
				}
			}
		case strings.HasSuffix(base, ".py"):
			if rel != "" && !seenPy[rel] {
				seenPy[rel] = true
				pyFiles = append(pyFiles, rel)
			}
			if len(raw) == 0 || len(raw) > maxPythonFileInspectBytes {
				continue
			}
			pf := AuditPythonBytes(raw, rel, hasAutoMap)
			if len(pf) > 0 {
				maliciousPyFound = true
				report.Findings = append(report.Findings, pf...)
			}
		}
	}

	if !maliciousPyFound && len(pyFiles) > 0 && hasAutoMap {
		slices.Sort(pyFiles)
		report.Findings = append(report.Findings, Finding{
			Code:     "custom_python_code",
			Severity: VerdictWarn,
			Subject:  strings.Join(pyFiles, ", "),
			Title:    "Model directory includes custom Python tokenizer/processor scripts",
			Message:  "No dangerous OS/network calls were found, but loading this model executes local Python scripts referenced by auto_map.",
			Details:  map[string]any{"files": pyFiles, "has_auto_map": true},
		})
	}

	return finalizeReport(report)
}

func normalizeRelPath(rel string) string {
	s := strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	if s == "" {
		return ""
	}
	return path.Clean(s)
}

func baseNameLower(rel string) string {
	return strings.ToLower(path.Base(normalizeRelPath(rel)))
}

func auditRemotePickles(files []RemoteFileEntry, hasSafetensors bool) []Finding {
	var findings []Finding
	for _, f := range files {
		rel := normalizeRelPath(f.RelPath)
		if rel == "" {
			continue
		}
		cand, isPt := isPickleCandidateName(path.Base(rel))
		if !cand || (!isPt && hasSafetensors) {
			continue
		}
		findings = append(findings, Finding{
			Code:     "unsafe_pickle_weights",
			Severity: VerdictBlock,
			Subject:  rel,
			Title:    "Unsafe PyTorch pickle weight file detected",
			Message:  fmt.Sprintf("%s uses Python pickle serialization, which can execute arbitrary code on load. Prefer .safetensors or .gguf weights.", rel),
			Details:  map[string]any{"file": rel},
		})
	}
	return findings
}

func detectRemoteAutoMap(files map[string][]byte, keys []string) bool {
	for _, k := range keys {
		base := baseNameLower(k)
		if base != "config.json" && base != "tokenizer_config.json" && base != "processor_config.json" {
			continue
		}
		raw := files[k]
		if len(raw) > maxTemplateInspectBytes {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			guardLogger().Warn("parse_remote_model_config_failed", slog.String("path", normalizeRelPath(k)), slog.String("error", err.Error()))
			continue
		}
		if doc["auto_map"] != nil || doc["model_file"] != nil {
			return true
		}
	}
	return false
}
