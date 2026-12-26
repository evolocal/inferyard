package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/evidence"
	"inferyard/internal/modelguard"
	"inferyard/internal/tuning"
)

const (
	modelAuditSpec   = "path!@ hash* source-url* family* json:b+"
	catalogBlockSpec = "id! repo publisher platform{huggingface|modelscope|ollama} scope{repo|revision|publisher|sha256|template_sha256} revision sha256:ss template-sha256:ss vector summary! evidence:ss severity{block|warn}=block status{active|revoked}=active revoked-reason models-dir$"
)

func resolveOptionalLinkPath(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	return evidence.AbsolutePreserveLinks(raw)
}

func handleModelAudit(a *parsedOpts) int {
	const cmd = "model audit"
	ctx, stop := termCtx()
	defer stop()
	targetPath := a.s("path")
	req := modelguard.LocalInspectRequest{
		ModelPath:    targetPath,
		SourceSHA256: a.s("hash"),
		SourceURL:    a.s("source-url"),
		FamilyHint:   a.s("family"),
	}
	if manifestPath, displayName, ok := detectOllamaManifestTarget(targetPath); ok {
		req.OllamaManifestPath = manifestPath
		req.ModelName = displayName
	}
	rep, err := modelguard.InspectLocalModel(ctx, req, modelguard.ActivePolicy())
	if err != nil {
		return emitIOError(cmd, err)
	}
	if a.b("json") {
		if rep.Blocked() {
			msg := primarySecurityMessage(rep)
			return emitFailure(cmd, exitBlocked, "blocked", modelguard.ErrorCodeBlocked, msg, rep.ToMap())
		}
		return emitOK(cmd, string(rep.Verdict), rep.ToMap())
	}
	printModelAuditHuman(os.Stdout, rep)
	if rep.Blocked() {
		return exitBlocked
	}
	return exitOK
}

func detectOllamaManifestTarget(targetPath string) (string, string, bool) {
	clean := filepath.Clean(strings.TrimSpace(targetPath))
	if clean == "" || clean == "." {
		return "", "", false
	}
	info, err := os.Stat(clean)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", false
	}
	low := strings.ToLower(clean)
	if strings.HasSuffix(low, ".gguf") || strings.HasSuffix(low, ".safetensors") || strings.HasSuffix(low, ".ninfer") {
		return "", "", false
	}
	slash := filepath.ToSlash(clean)
	idx := strings.Index(slash, "/manifests/")
	if idx < 0 {
		return "", "", false
	}
	rel := strings.TrimPrefix(slash[idx+len("/manifests/"):], "/")
	parts := strings.Split(rel, "/")
	if len(parts) < 3 {
		return clean, filepath.Base(clean), true
	}
	tag := parts[len(parts)-1]
	nameParts := parts[:len(parts)-1]
	if nameParts[0] == "registry.ollama.ai" {
		nameParts = nameParts[1:]
		if len(nameParts) >= 2 && nameParts[0] == "library" {
			nameParts = nameParts[1:]
		}
	}
	return clean, strings.Join(nameParts, "/") + ":" + tag, true
}

func printModelAuditHuman(w io.Writer, rep modelguard.Report) {
	_, _ = fmt.Fprintf(w, "Verdict:  %s\n", strings.ToUpper(string(rep.Verdict)))
	if rep.Target != "" {
		_, _ = fmt.Fprintf(w, "Target:   %s\n", rep.Target)
	}
	if rep.ModelName != "" {
		_, _ = fmt.Fprintf(w, "Model:    %s\n", rep.ModelName)
	}
	if rep.Format != "" {
		_, _ = fmt.Fprintf(w, "Format:   %s\n", rep.Format)
	}
	if rep.TemplateSHA256 != "" {
		trusted := "unverified"
		if rep.TemplateTrusted {
			trusted = "trusted"
		}
		_, _ = fmt.Fprintf(w, "Template: sha256:%s (%s)\n", rep.TemplateSHA256, trusted)
	}
	if rep.Blocked() {
		if rep.CanOverride {
			_, _ = fmt.Fprintln(w, "Override: allowed via --allow-unsafe-model (heuristic block)")
		} else {
			_, _ = fmt.Fprintln(w, "Override: forbidden (confirmed security advisory)")
		}
	}
	if len(rep.Findings) == 0 {
		_, _ = fmt.Fprintln(w, "Findings: none")
		return
	}
	_, _ = fmt.Fprintf(w, "Findings (%d):\n", len(rep.Findings))
	for _, f := range rep.Findings {
		adv := ""
		if f.AdvisoryID != "" {
			adv = " [" + f.AdvisoryID + "]"
		}
		_, _ = fmt.Fprintf(w, "  - [%s] %s%s (%s): %s\n", strings.ToUpper(string(f.Severity)), f.Code, adv, f.Subject, f.Title)
		if f.Message != "" {
			_, _ = fmt.Fprintf(w, "    %s\n", f.Message)
		}
		if f.Line > 0 {
			_, _ = fmt.Fprintf(w, "    line %d\n", f.Line)
		}
		if len(f.EvidenceURLs) > 0 {
			_, _ = fmt.Fprintf(w, "    evidence: %s\n", strings.Join(f.EvidenceURLs, ", "))
		}
	}
}

func primarySecurityMessage(rep modelguard.Report) string {
	if f, ok := rep.PrimaryFinding(); ok {
		if f.AdvisoryID != "" && f.Message != "" {
			return fmt.Sprintf("%s (%s): %s", cmp.Or(f.Title, "blocked by security advisory"), f.AdvisoryID, f.Message)
		}
		if f.Title != "" && f.Message != "" {
			return f.Title + ": " + f.Message
		}
		if f.Title != "" {
			return f.Title
		}
		if f.Message != "" {
			return f.Message
		}
	}
	return "model blocked by security check"
}

func handleCatalogBlock(a *parsedOpts) int {
	const cmd = "catalog block"
	secPath, adv, err := catalog.AddSecurityAdvisory(catalog.AddSecurityAdvisoryOptions{
		ModelsDir:      a.s("models-dir"),
		ID:             a.s("id"),
		Status:         a.s("status"),
		Severity:       modelguard.Verdict(a.s("severity")),
		Scope:          a.s("scope"),
		Platform:       a.s("platform"),
		Repo:           a.s("repo"),
		Publisher:      a.s("publisher"),
		Revision:       a.s("revision"),
		SHA256:         a.ss("sha256"),
		TemplateSHA256: a.ss("template-sha256"),
		Vector:         a.s("vector"),
		Summary:        a.s("summary"),
		EvidenceURLs:   a.ss("evidence"),
		RevokedReason:  a.s("revoked-reason"),
	})
	if err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{label: "catalog block failed"})
	}
	return emitOK(cmd, "updated", map[string]any{
		"path":     secPath,
		"advisory": adv,
	})
}

func emitTuneSecurityError(cmd string, jsonOut bool, err error) (int, bool) {
	var secErr *tuning.ModelSecurityBlockedError
	if !errors.As(err, &secErr) || secErr == nil {
		return 0, false
	}
	msg := cmp.Or(secErr.Message, "model blocked by security check")
	if jsonOut {
		return emitFailure(cmd, exitBlocked, "blocked", modelguard.ErrorCodeBlocked, msg, secErr.PreparationDetails()), true
	}
	_, _ = fmt.Fprintf(os.Stderr, "%s blocked by ModelGuard: %s\n", cmd, msg)
	return exitBlocked, true
}
