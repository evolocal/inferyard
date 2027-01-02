package provisioning

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"

	"inferyard/internal/logging"
	"inferyard/internal/modelguard"
)

func securityBlockedPrepErr(rep modelguard.Report) *PreparationError {
	msg := "model blocked by security check"
	if f, ok := rep.PrimaryFinding(); ok && f.Title != "" {
		msg = f.Title
	}
	return &PreparationError{
		Reason: modelguard.ErrorCodeBlocked,
		Code:   2,
		Details: map[string]any{
			"security_report": rep.ToMap(),
			"message":         msg,
		},
		Err: errors.New(msg),
	}
}

func isModelSecurityBlockedErr(err error) bool {
	if prep, ok := errors.AsType[*PreparationError](err); ok && prep != nil {
		return strings.TrimSpace(prep.Reason) == modelguard.ErrorCodeBlocked
	}
	return false
}

func checkAcquireSourceAdvisory(sourceURL, rawSource, primarySHA, hfEndpoint string) error {
	id := modelguard.SourceIdentity{
		SourceURL:   sourceURL,
		ModelName:   rawSource,
		FileSHA256s: []string{primarySHA},
	}
	if src, err := parseSourceWithEndpoint(sourceURL, hfEndpoint); err == nil {
		id.Platform = src.Platform
		id.Repo = src.Repository
		id.Revision = src.Revision
	} else if dirSrc, dErr := parseDirectorySourceWithEndpoint(sourceURL, false, hfEndpoint); dErr == nil {
		id.Platform = dirSrc.Platform
		id.Repo = dirSrc.Repository
		id.Revision = dirSrc.Revision
	}
	findings := modelguard.MatchAdvisory(id, modelguard.ActivePolicy())
	if len(findings) == 0 {
		return nil
	}
	hasBlock := false
	hasAdvisoryBlock := false
	for _, f := range findings {
		if f.Severity == modelguard.VerdictBlock {
			hasBlock = true
			if f.AdvisoryID != "" {
				hasAdvisoryBlock = true
			}
		}
	}
	if !hasBlock {
		return nil
	}
	rep := modelguard.Report{
		Verdict:     modelguard.VerdictBlock,
		Target:      cmp.Or(id.Repo, sourceURL, rawSource),
		ModelName:   cmp.Or(rawSource, id.Repo, sourceURL),
		CanOverride: !hasAdvisoryBlock,
		Findings:    findings,
	}
	return securityBlockedPrepErr(rep)
}

func auditStagedBundleDownload(ctx context.Context, outPath string, downloaded []downloadedBundleItem, recordFields map[string]any, allowUnsafe bool) error {
	repo, _ := recordFields["repository"].(string)
	rev, _ := recordFields["revision"].(string)
	plat, _ := recordFields["platform"].(string)
	srcURL, _ := recordFields["source_url"].(string)
	hasSafetensors := false
	for _, item := range downloaded {
		if strings.HasSuffix(strings.ToLower(item.relPath), ".safetensors") {
			hasSafetensors = true
			break
		}
	}
	pol := modelguard.ActivePolicy()
	overridden := false
	for _, item := range downloaded {
		partPath := filepath.Join(outPath, item.partName)
		rep, err := modelguard.AuditStagedFile(ctx, modelguard.StagedFileRequest{
			PartPath:       partPath,
			TargetRelPath:  item.relPath,
			ModelName:      cmp.Or(repo, path.Base(item.relPath)),
			SourcePlatform: plat,
			SourceRepo:     repo,
			SourceRevision: rev,
			SourceURL:      srcURL,
			FileSHA256:     item.sha256,
			HasSafetensors: hasSafetensors,
		}, pol)
		if err != nil {
			logging.Component("provisioning").Warn("audit_staged_file_failed", slog.String("path", partPath), slog.String("rel_path", item.relPath), slog.String("error", err.Error()))
			continue
		}
		if !rep.Blocked() {
			continue
		}
		if rep.HasAdvisoryBlock() || !allowUnsafe {
			quarantineStagedParts(outPath, downloaded)
			return securityBlockedPrepErr(rep)
		}
		overridden = true
		logging.Component("provisioning").Warn("model_security_override",
			slog.String("target", rep.Target),
			slog.String("rel_path", item.relPath),
			slog.String("verdict", string(rep.Verdict)),
		)
	}
	if overridden && recordFields != nil {
		recordFields["security_override"] = true
	}
	return nil
}

func quarantineStagedParts(outPath string, downloaded []downloadedBundleItem) {
	for _, item := range downloaded {
		cleanupParts(outPath, item.partName)
	}
	cleanupParts(outPath, "source.json.part")
}

func ensureBundleSubdirs(root *os.Root, dir string, created *[]string) error {
	var cur string
	for seg := range strings.SplitSeq(dir, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if cur == "" {
			cur = seg
		} else {
			cur += "/" + seg
		}
		info, err := root.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			if mkErr := root.Mkdir(cur, 0o755); mkErr != nil {
				return mkErr
			}
			*created = append(*created, cur)
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return os.ErrExist
		}
	}
	return nil
}

func shouldPreserveFailedBundleParts(resume bool, err error) bool {
	if resume {
		return true
	}
	if err == nil {
		return false
	}
	var prep *PreparationError
	if errors.As(err, &prep) && prep != nil {
		switch prep.Reason {
		case modelguard.ErrorCodeBlocked,
			"insufficient_disk_space",
			"sha256_mismatch",
			"checksum_mismatch",
			"size_mismatch",
			"invalid_source",
			"invalid_request",
			"output_exists",
			"unsafe_output_path",
			"symlink_rejected":
			return false
		}
	}
	return true
}

func cleanupFailedBundle(outPath string, resume bool, allowedParts map[string]bool, publishedFiles, createdDirs []string) {
	if resume {
		cleanupParts(outPath, "source.json.part")
	} else {
		for k := range allowedParts {
			cleanupParts(outPath, k)
		}
	}
	for i := len(publishedFiles) - 1; i >= 0; i-- {
		_ = os.Remove(filepath.Join(outPath, filepath.FromSlash(publishedFiles[i])))
	}
	for i := len(createdDirs) - 1; i >= 0; i-- {
		_ = os.Remove(filepath.Join(outPath, filepath.FromSlash(createdDirs[i])))
	}
}
