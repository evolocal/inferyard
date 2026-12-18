package engines

import (
	"context"
	"errors"
	"os"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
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
		return nil, &evidence.ContractError{
			Field:  "installation",
			Reason: "invalid type or non-finite number",
		}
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
	if ctx != nil && ctx.Err() != nil {
		return checkCancelledResult(), nil
	}
	provided := 0
	if opts.EnginePath != "" {
		provided++
	}
	if opts.RuntimeReceiptPath != "" {
		provided++
	}
	if opts.InstallationPath != "" {
		provided++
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
		Details:      nil,
	}
}

func localCheckDetails(eligible bool, reason, family, digest any) map[string]any {
	return map[string]any{
		"definition":          localCheckDefinition,
		"eligible":            eligible,
		"reason":              reason,
		"family":              family,
		"declaration_sha256":  digest,
		"verification_scope":  "installation_runtime_closure_only",
		"model_requests_sent": 0,
		"ready_to_run":        false,
	}
}

func contractBlockedResult(ce *evidence.ContractError) *CheckExecution {
	details := map[string]any{
		"reason": redactSensitiveText(ce.Reason),
	}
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

func checkInstallation(ctx context.Context, path string) (*CheckExecution, error) {
	installation, err := ReadInstallation(path)
	if err != nil {
		var ce *evidence.ContractError
		if errors.As(err, &ce) {
			return contractBlockedResult(ce), nil
		}
		var pe *evidence.PreflightError
		if errors.As(err, &pe) {
			reason := pe.Error()
			return &CheckExecution{
				ExitCode:     0,
				Status:       "checked",
				Completeness: "complete",
				Limitations:  []string{},
				Details:      localCheckDetails(false, reason, nil, nil),
				Result: &EngineCheck{
					Eligible:          false,
					Reason:            &reason,
					VerificationScope: "installation_runtime_closure_only",
					Limitations:       []string{},
					Status:            "checked",
				},
			}, nil
		}
		return nil, err
	}
	family := installation["family"]
	snapshot, _, err := config.FreezeValidatedInstallation(ctx, installation)
	if err == nil {
		err = config.VerifyFrozenInstallationSchema(ctx, snapshot)
	}
	if err != nil {
		if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
			return checkCancelledResult(), nil
		}
		var ce *evidence.ContractError
		if errors.As(err, &ce) {
			return contractBlockedResult(ce), nil
		}
		var pe *evidence.PreflightError
		if errors.As(err, &pe) {
			reason := pe.Error()
			famStr, _ := family.(string)
			var famPtr *string
			if famStr != "" {
				famPtr = &famStr
			}
			return &CheckExecution{
				ExitCode:     0,
				Status:       "checked",
				Completeness: "complete",
				Limitations:  []string{},
				Details:      localCheckDetails(false, reason, family, nil),
				Result: &EngineCheck{
					Eligible:          false,
					Reason:            &reason,
					Family:            famPtr,
					VerificationScope: "installation_runtime_closure_only",
					Limitations:       []string{},
					Status:            "checked",
				},
			}, nil
		}
		return nil, err
	}
	raw, err := canonicaljson.MarshalCompact(installation)
	if err != nil {
		return nil, err
	}
	digest := sha256Hex(raw)
	famStr, _ := family.(string)
	var famPtr *string
	if famStr != "" {
		famPtr = &famStr
	}
	return &CheckExecution{
		ExitCode:     0,
		Status:       "checked",
		Completeness: "complete",
		Limitations:  []string{},
		Details:      localCheckDetails(true, nil, family, digest),
		Result: &EngineCheck{
			Eligible:          true,
			Family:            famPtr,
			DeclarationSHA256: &digest,
			VerificationScope: "installation_runtime_closure_only",
			Limitations:       []string{},
			Status:            "checked",
		},
	}, nil
}
