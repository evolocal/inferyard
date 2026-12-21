package engines

import (
	"context"
	"errors"
	"os"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

// CheckOptions configures read-only engine verification.
// Exactly one of EnginePath, RuntimeReceiptPath, or InstallationPath must be set.
type CheckOptions struct {
	EnginePath         string
	RuntimeReceiptPath string
	InstallationPath   string
}

// CheckExecution holds the structured command result for engine check.
type CheckExecution struct {
	ExitCode     int
	Status       string
	Completeness string
	Limitations  []string
	Details      map[string]any
	Result       *EngineCheck
}

// ReadInstallation reads and validates a local-engine-installation.v1 JSON file.
func ReadInstallation(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(raw) {
		return nil, &evidence.PreflightError{Code: "local_engine_json_unreadable"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "local_engine_json_unreadable"}
	}
	obj, ok := parsed.(map[string]any)
	if !ok || obj == nil {
		return nil, &evidence.ContractError{Field: "installation", Reason: "invalid type or non-finite number"}
	}
	validated, err := config.ValidateInstallationDeclaration(obj)
	if err != nil {
		var ce *evidence.ContractError
		var pe *evidence.PreflightError
		if errors.As(err, &ce) || errors.As(err, &pe) {
			return nil, err
		}
		return nil, &evidence.PreflightError{Code: "local_engine_installation_unreadable"}
	}
	return validated, nil
}

// Check verifies a local installation declaration or legacy engine/runtime-receipt read-only.
func Check(ctx context.Context, opts CheckOptions) (*CheckExecution, error) {
	if ctxCancelled(ctx) {
		return checkCancelledResult(), nil
	}
	provided := 0
	for _, s := range []string{opts.EnginePath, opts.RuntimeReceiptPath, opts.InstallationPath} {
		if s != "" {
			provided++
		}
	}
	if provided != 1 {
		return &CheckExecution{
			ExitCode:     2,
			Status:       "blocked",
			Completeness: "incomplete",
			Limitations:  []string{"invalid_input"},
			Details: map[string]any{
				"reason": "exactly one of --engine, --runtime-receipt, or --installation is required",
			},
		}, nil
	}
	if opts.InstallationPath != "" {
		return checkInstallation(ctx, opts.InstallationPath)
	}
	return checkLegacyWithEnv(ctx, opts, defaultLegacyEnv())
}

func checkCancelledResult() *CheckExecution {
	return &CheckExecution{
		ExitCode:     130,
		Status:       "interrupted",
		Completeness: "incomplete",
		Limitations:  []string{"cancelled"},
	}
}

func checkedExecution(res *EngineCheck) *CheckExecution {
	res.Status = "checked"
	res.Limitations = []string{}
	return &CheckExecution{
		ExitCode:     0,
		Status:       "checked",
		Completeness: "complete",
		Limitations:  []string{},
		Details:      res.toDetails(),
		Result:       res,
	}
}

func contractBlockedResult(ce *evidence.ContractError) *CheckExecution {
	details := map[string]any{"reason": redaction.RedactSensitiveText(ce.Reason)}
	if ce.Field != "" {
		details["field"] = ce.Field
	}
	return &CheckExecution{
		ExitCode:     2,
		Status:       "blocked",
		Completeness: "incomplete",
		Limitations:  []string{"invalid_input"},
		Details:      details,
	}
}

func localCheckResult(eligible bool, reason, family, digest string) *CheckExecution {
	return checkedExecution(&EngineCheck{
		Eligible:          eligible,
		Reason:            strPtr(reason),
		Family:            strPtr(family),
		DeclarationSHA256: strPtr(digest),
		VerificationScope: "installation_runtime_closure_only",
	})
}

func checkInstallation(ctx context.Context, path string) (*CheckExecution, error) {
	installation, err := ReadInstallation(path)
	if err != nil {
		var ce *evidence.ContractError
		if errors.As(err, &ce) {
			return contractBlockedResult(ce), nil
		}
		var pe *evidence.PreflightError
		if errors.As(err, &pe) {
			return localCheckResult(false, pe.Error(), "", ""), nil
		}
		return nil, err
	}
	famStr, _ := installation["family"].(string)
	snapshot, _, err := config.FreezeValidatedInstallation(ctx, installation)
	if err == nil {
		err = config.VerifyFrozenInstallationSchema(ctx, snapshot)
	}
	if err != nil {
		if ctxCancelled(ctx) || errors.Is(err, context.Canceled) {
			return checkCancelledResult(), nil
		}
		var ce *evidence.ContractError
		if errors.As(err, &ce) {
			return contractBlockedResult(ce), nil
		}
		var pe *evidence.PreflightError
		if errors.As(err, &pe) {
			return localCheckResult(false, pe.Error(), famStr, ""), nil
		}
		return nil, err
	}
	raw, err := canonicaljson.MarshalCompact(installation)
	if err != nil {
		return nil, err
	}
	return localCheckResult(true, "", famStr, sha256Hex(raw)), nil
}
