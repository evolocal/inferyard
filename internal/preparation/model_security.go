package preparation

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/logging"
	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
)

type modelSecurityOverride struct {
	Overridden bool
	Report     modelguard.Report
}

func securityBlockedPrepErr(rep modelguard.Report) *provisioning.PreparationError {
	msg := "model blocked by security check"
	if f, ok := rep.PrimaryFinding(); ok && f.Title != "" {
		msg = f.Title
	}
	return &provisioning.PreparationError{
		Reason: modelguard.ErrorCodeBlocked,
		Code:   2,
		Details: map[string]any{
			"security_report": rep.ToMap(),
			"message":         msg,
		},
		Err: errors.New(msg),
	}
}

type modelSecurityHints struct {
	originalPath      string
	repo              string
	revision          string
	templateSubject   string
	templatePreloaded bool
}

func mergeAdvisoryFindings(rep *modelguard.Report, target, modelName string, extra []modelguard.Finding) {
	if len(extra) == 0 {
		return
	}
	seen := make(map[string]bool, len(rep.Findings)+len(extra))
	for _, f := range rep.Findings {
		seen[f.Code+"|"+f.Subject+"|"+f.AdvisoryID] = true
	}
	for _, f := range extra {
		k := f.Code + "|" + f.Subject + "|" + f.AdvisoryID
		if seen[k] {
			continue
		}
		seen[k] = true
		rep.Findings = append(rep.Findings, f)
	}
	hasAdvBlock := false
	verdict := modelguard.VerdictPass
	for _, f := range rep.Findings {
		if f.Severity == modelguard.VerdictBlock {
			verdict = modelguard.VerdictBlock
			if f.AdvisoryID != "" {
				hasAdvBlock = true
			}
		} else if f.Severity == modelguard.VerdictWarn && verdict == modelguard.VerdictPass {
			verdict = modelguard.VerdictWarn
		}
	}
	rep.Verdict = verdict
	rep.CanOverride = verdict != modelguard.VerdictBlock || !hasAdvBlock
	if rep.Target == "" {
		rep.Target = target
	}
	if rep.ModelName == "" {
		rep.ModelName = modelName
	}
}

func enforceModelSecurity(ctx context.Context, modelPath, modelName, familyHint string, preReadTpl []byte, allowUnsafe bool) (modelguard.Report, bool, error) {
	return enforceModelSecurityWithHints(ctx, modelPath, modelName, familyHint, modelSecurityHints{}, preReadTpl, allowUnsafe)
}

func enforceModelSecurityWithHints(ctx context.Context, modelPath, modelName, familyHint string, hints modelSecurityHints, preReadTpl []byte, allowUnsafe bool) (modelguard.Report, bool, error) {
	if err := checkCtx(ctx); err != nil {
		return modelguard.Report{}, false, err
	}
	trimmedPath := strings.TrimSpace(modelPath)
	origPath := strings.TrimSpace(hints.originalPath)
	declRepo := strings.TrimSpace(hints.repo)
	declRev := strings.TrimSpace(hints.revision)
	if trimmedPath == "" && origPath == "" && declRepo == "" && len(preReadTpl) == 0 {
		return modelguard.Report{}, false, nil
	}
	pol := modelguard.ActivePolicy()
	var rep modelguard.Report
	if trimmedPath != "" || len(preReadTpl) > 0 {
		var err error
		rep, err = modelguard.InspectLocalModel(ctx, modelguard.LocalInspectRequest{
			ModelPath:         trimmedPath,
			ModelName:         modelName,
			FamilyHint:        familyHint,
			SourceRepo:        declRepo,
			SourceRevision:    declRev,
			TemplateBytes:     preReadTpl,
			TemplateSubject:   hints.templateSubject,
			TemplatePreloaded: hints.templatePreloaded,
		}, pol)
		if err != nil {
			if cerr, ok := unwrapContextErr(ctx, err); ok {
				return modelguard.Report{}, false, cerr
			}
			logging.Component("preparation").Warn("inspect_local_model_failed", slog.String("path", trimmedPath), slog.String("error", err.Error()))
		}
	}
	if origPath != "" && origPath != trimmedPath {
		origID := modelguard.ReadSourceIdentityFromDir(origPath)
		if origID.Revision == "" {
			origID.Revision = declRev
		}
		mergeAdvisoryFindings(&rep, origPath, modelName, modelguard.MatchAdvisory(origID, pol))
	}
	if declRepo != "" {
		mergeAdvisoryFindings(&rep, trimmedPath, modelName, modelguard.MatchAdvisory(modelguard.SourceIdentity{
			Repo:      declRepo,
			Revision:  declRev,
			SourceURL: declRepo,
		}, pol))
	}
	if !rep.Blocked() {
		return rep, false, nil
	}
	if rep.HasAdvisoryBlock() || !allowUnsafe {
		return rep, false, securityBlockedPrepErr(rep)
	}
	logging.Component("preparation").Warn("model_security_override",
		slog.String("path", trimmedPath),
		slog.String("model", rep.ModelName),
		slog.String("verdict", string(rep.Verdict)),
	)
	return rep, true, nil
}

func enforceServeModelSecurity(ctx context.Context, modelPath string, opts ServePrepareOptions) error {
	return enforceServeModelSecurityWithPreloaded(ctx, modelPath, opts, nil)
}

func enforceServeModelSecurityWithPreloaded(ctx context.Context, modelPath string, opts ServePrepareOptions, pre *preloadedGGUF) error {
	hints := modelSecurityHints{originalPath: opts.ModelPath}
	var preReadTpl []byte
	if pre.matches(modelPath) {
		preReadTpl, hints.templateSubject = modelguard.ExtractGGUFTemplateFromMetadata(pre.meta)
		hints.templatePreloaded = true
	}
	_, _, err := enforceModelSecurityWithHints(ctx, modelPath, "", "", hints, preReadTpl, opts.AllowUnsafeModel)
	return err
}

func checkDeclaredSourceAdvisory(ctx context.Context, repo, revision string) error {
	if strings.TrimSpace(repo) == "" {
		return nil
	}
	_, _, err := enforceModelSecurityWithHints(ctx, "", "", "", modelSecurityHints{repo: repo, revision: revision}, nil, false)
	return err
}

func finalizeServePlanOutput(ctx context.Context, opts ServePrepareOptions, primaryModel, outDir string, plan *ServePlan) error {
	if plan.ModelPath != "" && plan.ModelPath != primaryModel {
		if err := enforceServeModelSecurity(ctx, plan.ModelPath, opts); err != nil {
			return err
		}
	}
	if !opts.SkipWritePlan && outDir != "" {
		planFile := "serve-plan.json"
		if opts.Formal {
			planFile = "serve-plan-formal.json"
		}
		var err error
		plan.PlanPath, err = writeAtomicJSON(ctx, outDir, planFile, *plan)
		return err
	}
	return nil
}

func checkCandidateModelSecurity(ctx context.Context, modelPath, modelName string, preReadTpl []byte, allowUnsafe bool) (*modelSecurityOverride, error) {
	return checkCandidateModelSecurityWithHints(ctx, modelPath, modelName, modelSecurityHints{}, preReadTpl, allowUnsafe)
}

func checkCandidateModelSecurityWithHints(ctx context.Context, modelPath, modelName string, hints modelSecurityHints, preReadTpl []byte, allowUnsafe bool) (*modelSecurityOverride, error) {
	rep, overridden, err := enforceModelSecurityWithHints(ctx, modelPath, modelName, "", hints, preReadTpl, allowUnsafe)
	if err != nil {
		return nil, err
	}
	if !overridden {
		return nil, nil
	}
	return &modelSecurityOverride{Overridden: true, Report: rep}, nil
}

func checkSecondaryCandidateModelSecurity(ctx context.Context, bctx *candBatchContext, resolvedModel, displayName string, tplRaw []byte) error {
	if resolvedModel == "" || resolvedModel == bctx.modelInput {
		return nil
	}
	ov, err := checkCandidateModelSecurity(ctx, resolvedModel, displayName, tplRaw, bctx.opts.AllowUnsafeModel)
	if err != nil {
		return err
	}
	if ov != nil && ov.Overridden {
		bctx.securityOverride = ov
	}
	return nil
}

func applySecurityOverrideMetadata(details map[string]any, ov *modelSecurityOverride) {
	if details == nil || ov == nil || !ov.Overridden {
		return
	}
	details["security_override"] = true
	details["security_report"] = ov.Report.ToMap()
}

func finalizeLocalCandidateDetails(
	ctx context.Context, outDir *candOutputDir, bctx *candBatchContext, target candBundleTarget,
	spec candPreparedLaunch, candidatePath, declSHA string,
) (map[string]any, map[string]any, error) {
	details := candBaseDetails(outDir.path)
	details["candidate"], details["installation"], details["declaration_sha256"] = candidatePath, filepath.Join(target.out, "installation.json"), declSHA
	details["family"], details["model"], details["bundle"] = bctx.family, spec.model, target.resolvedPath
	if spec.polystrataCfgPath != "" {
		details["polystrata_config"] = spec.polystrataCfgPath
	}
	applySecurityOverrideMetadata(details, bctx.securityOverride)
	saved, err := outDir.finish("preparation.json", "local-engine-candidate.v1", details)
	if err != nil {
		return nil, nil, err
	}
	desc, err := config.DescribeCandidate(ctx, candidatePath, config.DescribeOptions{StateDir: bctx.opts.MLXStateDir})
	return deepCopyMap(saved), map[string]any{
		"bundle": target.resolvedPath, "bundle_id": firstNonEmpty(strVal(target.bundle["bundle_id"]), pathStem(target.resolvedPath)),
		"out": outDir.path, "candidate": candidatePath, "description": desc,
	}, wrapPrepError(err)
}

func finalizePrismCandidateDetails(
	outDir *candOutputDir, preflight, candidatePath, templatePath, manifestPath, bundlePath, results, mode string,
	cfg map[string]any, engineID, modelID config.FileIdentity, secOv *modelSecurityOverride,
) (map[string]any, error) {
	details := candBaseDetails(outDir.path)
	details["candidate"], details["template"], details["runtime_library_manifest"] = candidatePath, templatePath, manifestPath
	details["bundle"], details["results"], details["model"] = bundlePath, results, modelID.Path
	details["engine_sha256"], details["mode"] = engineID.SHA256, mode
	details["preparation"], details["description"] = filepath.Join(outDir.path, "preparation.json"), config.DescribeLegacyConfig(cfg)
	if resolvedPF, rErr := evidence.ResolvePath(preflight); preflight != "" && rErr == nil {
		details["device_preflight"] = resolvedPF
	}
	applySecurityOverrideMetadata(details, secOv)
	return outDir.finish("preparation.json", "config_candidate.v1", details)
}
