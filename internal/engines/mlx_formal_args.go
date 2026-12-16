package engines

import "inferyard/internal/evidence"

// ValidateFormalMLXExtraArgs verifies that every flag in args belongs to the supported
// formal MLX tuning whitelist with valid, non-duplicated, and mutually compatible values.
func ValidateFormalMLXExtraArgs(args []string) error {
	return evidence.ValidateFormalMLXExtraArgs(args)
}

// ValidateFormalMLXStartupFlags checks any optional formal MLX tuning flags present in
// a full mlx-lm startup_args slice (ignoring unrelated entrypoint/model/network flags).
func ValidateFormalMLXStartupFlags(args []string) error {
	return evidence.ValidateFormalMLXStartupFlags(args)
}
