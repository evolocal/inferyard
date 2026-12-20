package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/catalog"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
	"inferyard/internal/redaction"
)

const (
	exitOK          = 0
	exitBlocked     = 2
	exitIncomplete  = 3
	exitError       = 4
	exitInterrupted = 130
)

var (
	safePrimaryReasonRE    = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)*$`)
	safeStructuredReasonRE = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)*(?::[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,62}[A-Za-z0-9])?){0,3}$`)
)

type commandResult struct {
	Command      string   `json:"command"`
	Status       string   `json:"status"`
	Completeness string   `json:"completeness"`
	RunID        *string  `json:"run_id"`
	EvidenceDir  *string  `json:"evidence_dir"`
	Limitations  []string `json:"limitations"`
	Details      any      `json:"details"`
}

type cmdErrCfg struct {
	ctx            context.Context
	label          string
	successStatus  string
	includeCause   bool
	dedupeCause    bool
	catchOSError   bool
	rawIOStderr    bool
	unknownBlocked bool
}

type flagSpec struct {
	maxArgs  int
	required []string
	noFalse  []string
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func safeReason(raw, fallback string) string {
	if len(raw) < 2 || strings.Contains(raw, "://") || strings.Contains(raw, "..") ||
		strings.ContainsAny(raw, "/\\@\r\n\t") || redaction.RedactSensitiveText(raw) != raw {
		return fallback
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return fallback
		}
	}
	if len(raw) <= 128 && safeStructuredReasonRE.MatchString(raw) {
		return raw
	}
	if prefix, _, ok := strings.Cut(raw, ":"); ok && len(prefix) >= 2 && len(prefix) <= 64 &&
		strings.ContainsRune(prefix, '_') && safePrimaryReasonRE.MatchString(prefix) {
		return prefix
	}
	return fallback
}

func writeJSONLine(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func emitOK(cmd, status string, details any) int {
	return emitResult(exitOK, commandResult{
		Command: cmd, Status: status, Completeness: "complete", Limitations: []string{}, Details: details,
	})
}

func emitResult(code int, res commandResult) int {
	if res.Limitations == nil {
		res.Limitations = []string{}
	}
	if detailsMap, ok := res.Details.(map[string]any); ok || res.Details == nil {
		var runIDVal, evDirVal, det any
		if res.RunID != nil {
			runIDVal = *res.RunID
		}
		if res.EvidenceDir != nil {
			evDirVal = *res.EvidenceDir
		}
		if ok {
			det = detailsMap
		}
		limits := make([]any, len(res.Limitations))
		for i, l := range res.Limitations {
			limits[i] = l
		}
		env := map[string]any{
			"command": res.Command, "status": res.Status, "completeness": res.Completeness,
			"run_id": runIDVal, "evidence_dir": evDirVal, "limitations": limits, "details": det,
		}
		if raw, err := canonicaljson.MarshalCompact(env); err == nil {
			if len(raw) == 0 || raw[len(raw)-1] != '\n' {
				raw = append(raw, '\n')
			}
			if _, wErr := os.Stdout.Write(raw); wErr != nil {
				_, _ = fmt.Fprintf(os.Stderr, "write result: %v\n", wErr)
				return exitError
			}
			return code
		}
	}
	if err := writeJSONLine(os.Stdout, res); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "encode result: %v\n", err)
		return exitError
	}
	return code
}

func emitFailure(cmd string, code int, status, limitation, stderrMsg string, details any) int {
	if stderrMsg != "" {
		_, _ = fmt.Fprintln(os.Stderr, stderrMsg)
	}
	return emitResult(code, commandResult{
		Command: cmd, Status: status, Completeness: "incomplete",
		Limitations: []string{limitation}, Details: details,
	})
}

func emitBlocked(cmd, field, reason string) int {
	clean := cmp.Or(strings.TrimSpace(reason), "invalid_input")
	details := map[string]any{"reason": clean}
	if field != "" {
		details["field"] = field
	}
	return emitFailure(cmd, exitBlocked, "blocked", "invalid_input", fmt.Sprintf("%s: %s", field, clean), details)
}

func emitArgumentError(cmd, reason string) int {
	clean := cmp.Or(strings.TrimSpace(reason), "invalid arguments")
	return emitFailure(cmd, exitBlocked, "blocked", "invalid_input", "invalid arguments: "+clean, map[string]any{"reason": clean})
}

func emitIOError(cmd string, err error) int {
	return emitFailure(cmd, exitError, "error", "io_error", fmt.Sprintf("%s: %v", cmd, err), nil)
}

func emitIOFailure(cmd, stderrMsg string) int {
	return emitFailure(cmd, exitError, "error", "io_error", cmp.Or(stderrMsg, "local input/output error; check file accessibility"), nil)
}

func emitCancelled(cmd string) int {
	return emitFailure(cmd, exitInterrupted, "interrupted", "cancelled", "cancelled", nil)
}

func isHelpArg(arg string) bool { return arg == "-h" || arg == "--help" }

func hasHelpFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if isHelpArg(a) {
			return true
		}
	}
	return false
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func parseFlags(fs *flag.FlagSet, cmd string, args []string, spec flagSpec) (int, bool) {
	if hasHelpFlag(args) {
		fs.SetOutput(os.Stdout)
		_, _ = fmt.Fprintf(os.Stdout, "usage: inferyard %s [options]\n", cmd)
		fs.PrintDefaults()
		return exitOK, false
	}
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stdout)
			_, _ = fmt.Fprintf(os.Stdout, "usage: inferyard %s [options]\n", cmd)
			fs.PrintDefaults()
			return exitOK, false
		}
		return emitArgumentError(cmd, err.Error()), false
	}
	if spec.maxArgs >= 0 && fs.NArg() > spec.maxArgs {
		return emitArgumentError(cmd, "unexpected positional arguments"), false
	}
	var badFalse string
	if len(spec.noFalse) > 0 {
		fs.Visit(func(f *flag.Flag) {
			if badFalse == "" && slices.Contains(spec.noFalse, f.Name) && f.Value.String() == "false" {
				badFalse = f.Name
			}
		})
	}
	if badFalse != "" {
		return emitArgumentError(cmd, "--"+badFalse+" does not accept false"), false
	}
	for _, req := range spec.required {
		if !flagWasSet(fs, req) {
			return emitArgumentError(cmd, "--"+req+" is required"), false
		}
	}
	return exitOK, true
}

func dispatchSubcommand(cmd string, args []string, subList string, handlers map[string]func([]string) int) int {
	if len(args) == 0 {
		return emitArgumentError(cmd, "expected subcommand: "+subList)
	}
	if isHelpArg(args[0]) {
		_, _ = fmt.Fprintf(os.Stdout, "usage: inferyard %s <%s> [options]\n", cmd, subList)
		return exitOK
	}
	if fn, ok := handlers[args[0]]; ok {
		return fn(args[1:])
	}
	return emitArgumentError(cmd, "unknown subcommand: "+args[0])
}

func canonicalPath(raw string) string {
	if raw == "" {
		return ""
	}
	if resolved, err := evidence.ResolvePath(raw); err == nil && resolved != "" {
		return resolved
	}
	if abs, err := filepath.Abs(raw); err == nil {
		return abs
	}
	return filepath.Clean(raw)
}

func preserveLinkPath(raw string) (string, error) { return evidence.AbsolutePreserveLinks(raw) }

func preserveLinkPaths(raws []string) ([]string, error) {
	if len(raws) == 0 {
		return nil, nil
	}
	out := make([]string, len(raws))
	for i, raw := range raws {
		abs, err := evidence.AbsolutePreserveLinks(raw)
		if err != nil {
			return nil, err
		}
		out[i] = abs
	}
	return out, nil
}

func isOSError(err error) bool {
	var pe *os.PathError
	var le *os.LinkError
	var se *os.SyscallError
	return errors.As(err, &pe) || errors.As(err, &le) || errors.As(err, &se) ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrExist)
}

func emitProvisionedIOError(cmd string, cfg cmdErrCfg) int {
	if cfg.catchOSError && cfg.label != "" {
		return emitIOFailure(cmd, cfg.label+": io_error")
	}
	return emitIOFailure(cmd, "")
}

func emitPreparationErr(cmd string, cfg cmdErrCfg, pe *provisioning.PreparationError) int {
	code := cmp.Or(pe.Code, exitBlocked)
	reason := cmp.Or(strings.TrimSpace(pe.Reason), "invalid_input")
	suffix := ""
	if cfg.includeCause && pe.Details != nil {
		if cause, _ := pe.Details["failure_cause"].(string); cause != "" && (!cfg.dedupeCause || cause != reason) {
			suffix = " (" + cause + ")"
		}
	}
	status := "error"
	switch code {
	case exitInterrupted:
		status = "interrupted"
	case exitBlocked:
		status = "blocked"
	}
	var det any
	if pe.Details != nil {
		det = pe.Details
	}
	return emitFailure(cmd, code, status, reason, fmt.Sprintf("%s: %s%s", cmp.Or(cfg.label, "preparation failed"), reason, suffix), det)
}

func emitCmdError(cmd string, err error, cfg cmdErrCfg) int {
	var pe *provisioning.PreparationError
	hasPrep := errors.As(err, &pe)
	if !hasPrep {
		var cpe *config.PreparationError
		var catDet catalog.PreparationErrorDetailer
		if errors.As(err, &cpe) {
			pe, hasPrep = provisioning.NewPrepError(cpe.Reason, cpe.Code, nil), true
		} else if errors.As(err, &catDet) {
			pe, hasPrep = provisioning.NewPrepError(catDet.PreparationReason(), catDet.PreparationCode(), catDet.PreparationDetails()), true
		}
	}
	if hasPrep && pe.Code == exitInterrupted {
		return emitPreparationErr(cmd, cfg, pe)
	}
	if errors.Is(err, context.Canceled) || (cfg.ctx != nil && errors.Is(cfg.ctx.Err(), context.Canceled)) {
		return emitCancelled(cmd)
	}
	if hasPrep {
		return emitPreparationErr(cmd, cfg, pe)
	}
	var uf *evidence.UnsupportedFormatError
	if errors.As(err, &uf) {
		stderrMsg := "unsupported_format; use the original project for historical data"
		var supported any = []int{}
		if cfg.rawIOStderr {
			stderrMsg = fmt.Sprintf("%s: %s", cmd, uf.Error())
			if len(uf.SupportedLabels) > 0 {
				supported = uf.SupportedLabels
			} else if len(uf.SupportedVersions) > 0 {
				supported = uf.SupportedVersions
			}
		} else if len(uf.SupportedVersions) > 0 {
			supported = uf.SupportedVersions
		} else if len(uf.SupportedLabels) > 0 {
			supported = uf.SupportedLabels
		}
		return emitFailure(cmd, exitBlocked, "blocked", "unsupported_format", stderrMsg, map[string]any{
			"artifact": uf.Artifact, "saved_version": uf.SavedVersion, "supported_versions": supported,
		})
	}
	var auf *analysis.UnsupportedFormatError
	if errors.As(err, &auf) {
		supported := auf.Supported
		if supported == nil {
			supported = []any{}
		}
		return emitFailure(cmd, exitBlocked, "blocked", "unsupported_format", fmt.Sprintf("%s: %s", cmd, auf.Error()), map[string]any{
			"artifact": auf.Artifact, "saved_version": auf.Found, "supported_versions": supported,
		})
	}
	var ece *evidence.ContractError
	if errors.As(err, &ece) {
		reason := cmp.Or(redaction.RedactSensitiveText(strings.TrimSpace(ece.Reason)), "invalid_input")
		return emitFailure(cmd, exitBlocked, "blocked", "invalid_input", redaction.RedactSensitiveText(ece.Error()), map[string]any{"field": ece.Field, "reason": reason})
	}
	var bce *bundles.ContractError
	if errors.As(err, &bce) {
		reason := cmp.Or(redaction.RedactSensitiveText(strings.TrimSpace(bce.Reason)), "invalid_input")
		return emitFailure(cmd, exitBlocked, "blocked", "invalid_input", redaction.RedactSensitiveText(bce.Error()), map[string]any{"field": bce.Field, "reason": reason})
	}
	var pfe *evidence.PreflightError
	if errors.As(err, &pfe) {
		code := safeReason(cmp.Or(pfe.Code, pfe.Message), "preflight_blocked")
		msg := "preflight blocked; verify configuration, identity and service readiness"
		if code == "windows_phase2_live_not_supported" {
			msg = "Windows live experiments are not supported yet"
		}
		return emitFailure(cmd, exitBlocked, "blocked", code, msg, nil)
	}
	var ee *evidence.EvidenceError
	if errors.As(err, &ee) {
		return emitFailure(cmd, exitError, "error", safeReason(cmp.Or(ee.Code, ee.Message), "evidence_error"), "evidence integrity or storage error", nil)
	}
	var aee *analysis.EvidenceError
	if errors.As(err, &aee) {
		return emitFailure(cmd, exitError, "error", safeReason(aee.Code, "evidence_error"), "evidence integrity or storage error", nil)
	}
	if isOSError(err) {
		if cfg.rawIOStderr {
			return emitIOError(cmd, err)
		}
		return emitProvisionedIOError(cmd, cfg)
	}
	if cfg.unknownBlocked {
		return emitBlocked(cmd, cmd, err.Error())
	}
	detail := redaction.RedactSensitiveText(strings.TrimSpace(err.Error()))
	return emitFailure(cmd, exitError, "error", "tool_internal_error", "internal tool error: "+detail, map[string]any{"detail": detail})
}

func runProvisioned(cmd string, cfg cmdErrCfg, fn func(context.Context) (map[string]any, error)) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	details, err := fn(ctx)
	if err != nil {
		cfg.ctx = ctx
		return emitCmdError(cmd, err, cfg)
	}
	var det any
	if details != nil {
		det = details
	}
	return emitOK(cmd, cmp.Or(cfg.successStatus, "prepared"), det)
}

func parseTransferTimeout(sec float64) time.Duration {
	if math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 {
		return -1
	}
	if sec > 1e9 {
		sec = 1e9
	}
	if d := time.Duration(sec * float64(time.Second)); d > 0 {
		return d
	}
	return time.Nanosecond
}

// explicitFlagString preserves explicit empty string flags as an invalid sentinel (" ")
// when the underlying provisioning validator treats "" as unset.
func explicitFlagString(fs *flag.FlagSet, name, val string) string {
	if val == "" && flagWasSet(fs, name) {
		return " "
	}
	return val
}

func progressEmitterIfEnabled(enabled bool) *provisioning.ProgressEmitter {
	if !enabled {
		return nil
	}
	return provisioning.NewProgressEmitter(os.Stderr, nil)
}

func stringSliceFromAny(v any) []string {
	if ss, ok := v.([]string); ok && ss != nil {
		return ss
	}
	raw, ok := v.([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
