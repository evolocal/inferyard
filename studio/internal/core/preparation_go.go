package core

import (
	"cmp"
	"context"
	"errors"
	iyconfig "inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
	"strings"
)

var (
	prepareServePlan      = preparation.PrepareServePlanTyped
	createCandidate       = preparation.CreateCandidate
	createLocalCandidates = preparation.CreateLocalCandidates
	bindService           = preparation.BindService
)

func SetTestPrepareServePlan(fn func(context.Context, preparation.ServePrepareOptions) (preparation.ServePlan, error)) func() {
	prev := prepareServePlan
	prepareServePlan = fn
	return func() { prepareServePlan = prev }
}

func SetTestCreateCandidate(fn func(context.Context, preparation.CreateCandidateOptions) (map[string]any, error)) func() {
	prev := createCandidate
	createCandidate = fn
	return func() { createCandidate = prev }
}

func SetTestCreateLocalCandidates(fn func(context.Context, preparation.CreateCandidateOptions) (map[string]any, error)) func() {
	prev := createLocalCandidates
	createLocalCandidates = fn
	return func() { createLocalCandidates = prev }
}

func SetTestBindService(fn func(context.Context, preparation.BindServiceOptions) (map[string]any, error)) func() {
	prev := bindService
	bindService = fn
	return func() { bindService = prev }
}

func runPreparationTyped[T any](s *Service, ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if ctx == nil {
		ctx = cmp.Or[context.Context](s.ctx, context.Background())
	}
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	if !s.beginExec() {
		return zero, context.Canceled
	}
	defer s.execWG.Done()
	return fn(ctx)
}

func (s *Service) runPreparation(ctx context.Context, fn func(context.Context) (map[string]any, error)) (map[string]any, error) {
	return runPreparationTyped(s, ctx, fn)
}

func isPreparationCancelled(ctx context.Context, err error) bool {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var prep *provisioning.PreparationError
	if errors.As(err, &prep) && prep.Code == inferyard.ExitCancelled {
		return true
	}
	var cPrep *iyconfig.PreparationError
	return errors.As(err, &cPrep) && cPrep.Code == inferyard.ExitCancelled
}

type classifiedPrepError struct {
	cancelled   bool
	exitCode    int
	limitations []string
	details     map[string]any
}

func classifyPrepTypeError(err error) (classifiedPrepError, bool) {
	var prep *provisioning.PreparationError
	if errors.As(err, &prep) {
		exitCode := cmp.Or(prep.Code, inferyard.ExitBlocked)
		reason := cmp.Or(strings.TrimSpace(prep.Reason), "invalid_input")
		return classifiedPrepError{exitCode: exitCode, limitations: []string{reason}, details: prep.Details}, true
	}
	var cPrep *iyconfig.PreparationError
	if errors.As(err, &cPrep) {
		exitCode := cmp.Or(cPrep.Code, inferyard.ExitBlocked)
		reason := cmp.Or(strings.TrimSpace(cPrep.Reason), "invalid_input")
		return classifiedPrepError{exitCode: exitCode, limitations: []string{reason}}, true
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) {
		return classifiedPrepError{
			exitCode:    inferyard.ExitBlocked,
			limitations: []string{"invalid_input"},
			details:     map[string]any{"field": ce.Field, "reason": ce.Reason},
		}, true
	}
	return classifiedPrepError{}, false
}

func classifyEvidencePrepError(err error) (classifiedPrepError, bool) {
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		reason := cmp.Or(strings.TrimSpace(pe.Code), "preflight_blocked")
		return classifiedPrepError{exitCode: inferyard.ExitBlocked, limitations: []string{reason}}, true
	}
	var uf *evidence.UnsupportedFormatError
	if errors.As(err, &uf) {
		return classifiedPrepError{
			exitCode:    inferyard.ExitBlocked,
			limitations: []string{"unsupported_format"},
			details:     map[string]any{"artifact": uf.Artifact, "saved_version": uf.SavedVersion},
		}, true
	}
	var ee *evidence.EvidenceError
	if errors.As(err, &ee) {
		reason := cmp.Or(strings.TrimSpace(ee.Code), "evidence_error")
		return classifiedPrepError{exitCode: inferyard.ExitToolError, limitations: []string{reason}}, true
	}
	if isProvisioningIOError(err) {
		return classifiedPrepError{exitCode: inferyard.ExitToolError, limitations: []string{"io_error"}}, true
	}
	return classifiedPrepError{}, false
}

func classifyPreparationError(ctx context.Context, err error) classifiedPrepError {
	if isPreparationCancelled(ctx, err) {
		return classifiedPrepError{cancelled: true, exitCode: inferyard.ExitCancelled}
	}
	if err == nil {
		return classifiedPrepError{exitCode: inferyard.ExitToolError}
	}
	if c, ok := classifyPrepTypeError(err); ok {
		return c
	}
	if c, ok := classifyEvidencePrepError(err); ok {
		return c
	}
	return classifiedPrepError{
		exitCode: inferyard.ExitToolError,
		details:  map[string]any{"detail": err.Error()},
	}
}

func buildPrepAPIError(code string, c classifiedPrepError) *ApiError {
	e := Err(code)
	populateDirectExecutionError(e, c.limitations, c.details)
	return e
}

func preparationErrorToAPI(ctx context.Context, err error) *ApiError {
	c := classifyPreparationError(ctx, err)
	if c.cancelled {
		return Err("cancelled")
	}
	code := "cli_error"
	if c.exitCode == inferyard.ExitBlocked {
		code = "cli_blocked"
	}
	return buildPrepAPIError(code, c)
}

func servePrepareErrorToAPI(ctx context.Context, err error) *ApiError {
	c := classifyPreparationError(ctx, err)
	if c.cancelled {
		return Err("cancelled")
	}
	code := "cli_error"
	if len(c.limitations) > 0 {
		code = c.limitations[0]
	}
	return buildPrepAPIError(code, c)
}

func localCandidatePrepError(ctx context.Context, err error, installation string) *ApiError {
	apiErr := preparationErrorToAPI(ctx, err)
	if apiErr.Code == "cancelled" {
		return apiErr
	}
	if installation != "" && len(apiErr.Limitations) > 0 && strings.HasPrefix(apiErr.Limitations[0], "local_engine_") {
		return &ApiError{Code: "local_engine_installation_rejected", Limitations: apiErr.Limitations}
	}
	return apiErr
}

func finishWizardPreparationError(ctx context.Context, err error) (WizardResult, *ApiError) {
	result := WizardResult{Tasks: []RunTask{}}
	c := classifyPreparationError(ctx, err)
	if c.cancelled {
		return result, Err("cancelled")
	}
	if len(c.limitations) == 0 {
		return result, Err("internal_error")
	}
	result.Status, result.ExitCode = inferyard.MapExitCode(c.exitCode), c.exitCode
	result.Limitations = filterFixedReasons(c.limitations)
	return result, nil
}

func buildBindServiceOptions(candidate, out string, pid int64, endpoint string) (preparation.BindServiceOptions, *ApiError) {
	if candidate == "" || out == "" || pid <= 0 || endpoint == "" {
		return preparation.BindServiceOptions{}, Err("invalid_request")
	}
	return preparation.BindServiceOptions{
		CandidatePath: CandidateFile(candidate),
		PID:           int(pid),
		Endpoint:      endpoint,
		OutDir:        out,
	}, nil
}

func (s *Service) resolveCommunityEngineLocator(name, platform string) (string, string, *ApiError) {
	for _, entry := range s.registry().engines {
		if entry.engine.Name != name {
			continue
		}
		if entry.installation != "" {
			return "", "", Err("local_engine_requires_explicit_candidate")
		}
		if platform == "windows" {
			if entry.receipt == "" {
				return "", "", Err("runtime_receipt_missing")
			}
			return "", entry.receipt, nil
		}
		return entry.path, "", nil
	}
	return "", "", Err("not_found")
}
