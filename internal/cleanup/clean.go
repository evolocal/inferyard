package cleanup

import (
	"errors"
	"fmt"
	"strings"
)

const (
	ScopeIntermediates = "intermediates"
	ScopeAll           = "all"

	ModeWorkspace = "workspace"
	ModeMatrix    = "matrix"
)

// Options configures a workspace or matrix cleanup run.
type Options struct {
	Workspace         string
	MatrixDir         string
	Scope             string
	DryRun            bool
	Yes               bool
	HostLockPath      string
	ProcessStartTicks func(pid int) (int64, error)
}

// Result describes the planned or executed cleanup outcome.
type Result struct {
	Mode           string   `json:"mode"`
	Root           string   `json:"root"`
	Scope          string   `json:"scope"`
	DryRun         bool     `json:"dry_run"`
	Targets        []string `json:"targets"`
	TargetCount    int      `json:"target_count"`
	Removed        []string `json:"removed"`
	RemovedCount   int      `json:"removed_count"`
	ReclaimedBytes int64    `json:"reclaimed_bytes"`
}

// ToDetails converts Result into a canonicaljson-safe details map for CLI envelopes.
func (r Result) ToDetails() map[string]any {
	targets := r.Targets
	if targets == nil {
		targets = []string{}
	}
	removed := r.Removed
	if removed == nil {
		removed = []string{}
	}
	return map[string]any{
		"mode":            r.Mode,
		"root":            r.Root,
		"scope":           r.Scope,
		"dry_run":         r.DryRun,
		"targets":         targets,
		"target_count":    len(targets),
		"removed":         removed,
		"removed_count":   len(removed),
		"reclaimed_bytes": r.ReclaimedBytes,
	}
}

// BlockedError represents a structured policy or safety refusal (CLI exit code 2).
type BlockedError struct {
	Code    string
	Field   string
	Message string
}

func (e *BlockedError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Code
}

// IsBlocked extracts a *BlockedError from err if present.
func IsBlocked(err error) (*BlockedError, bool) {
	var target *BlockedError
	if errors.As(err, &target) && target != nil {
		return target, true
	}
	return nil, false
}

// Run validates options, checks active locks and safety boundaries, and either
// previews (--dry-run) or deletes the matched cleanup targets.
func Run(opts Options) (Result, error) {
	ws := strings.TrimSpace(opts.Workspace)
	mx := strings.TrimSpace(opts.MatrixDir)
	if ws != "" && mx != "" {
		return Result{}, &BlockedError{
			Code:    "invalid_input",
			Message: "--workspace and --matrix-dir are mutually exclusive",
		}
	}

	scope := strings.TrimSpace(opts.Scope)
	if scope == "" {
		scope = ScopeIntermediates
	}
	if scope != ScopeIntermediates && scope != ScopeAll {
		return Result{}, &BlockedError{
			Code:    "invalid_input",
			Field:   "scope",
			Message: fmt.Sprintf("invalid --scope %q: choose from 'intermediates' or 'all'", scope),
		}
	}
	if scope == ScopeAll && !opts.DryRun && !opts.Yes {
		return Result{}, &BlockedError{
			Code:    "confirmation_required",
			Field:   "yes",
			Message: "--scope all requires --yes (or pass --dry-run to preview)",
		}
	}

	opts.Workspace = ws
	opts.MatrixDir = mx
	opts.Scope = scope

	if mx != "" {
		return cleanMatrixDir(opts)
	}
	return cleanWorkspace(opts)
}
