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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/catalog"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/provisioning"
	"inferyard/internal/redaction"
)

const exitOK, exitBlocked, exitIncomplete, exitError, exitInterrupted = 0, 2, 3, 4, 130

var (
	version                = ""
	installSource          = "release"
	safePrimaryReasonRE    = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)*$`)
	safeStructuredReasonRE = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)*(?::[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,62}[A-Za-z0-9])?){0,3}$`)
	rawBlockedCfg          = cmdErrCfg{rawIOStderr: true, unknownBlocked: true}
	commandHandlers        = map[string]func([]string) int{
		"--version": runVersion, "-V": runVersion, "version": runVersion, "--schema": runSchema,
		"--versions": func([]string) int {
			info := detectCurrentInstallInfo()
			return emitJSONOut("versions", map[string]any{
				"tool_version": effectiveVersion(), "source": info.ManagedBy, "schema_version": 3, "supported_schema_versions": []int{3},
				"runtime": "go", "go_version": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH,
				"executable_path": info.ExecutablePath, "resolved_path": info.ResolvedPath, "managed_by": info.ManagedBy,
			}, exitOK)
		},
	}
)

func init() {
	if strings.TrimSpace(version) == "" {
		version = embedded.ToolVersion()
	}
}
func main() { os.Exit(run(os.Args[1:])) }
func registerCmds(m map[string]func([]string) int) {
	for k, v := range m {
		commandHandlers[k] = v
	}
}
func effectiveVersion() string {
	return cmp.Or(strings.TrimPrefix(strings.TrimSpace(version), "v"), embedded.ToolVersion())
}
func pick[T any](cond bool, t, f T) T {
	if cond {
		return t
	}
	return f
}
func strPtrIf(s string) *string { return pick(s == "", (*string)(nil), &s) }
func derefStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
func isHelpArg(a string) bool                        { return a == "-h" || a == "--help" }
func stringField(m map[string]any, k string) string  { v, _ := m[k].(string); return v }
func resolveExplicitPath(raw string) string          { return canonicalPath(cmp.Or(raw, ".")) }
func termCtx() (context.Context, context.CancelFunc) { return signalCtx(os.Interrupt, syscall.SIGTERM) }
func signalCtx(sig ...os.Signal) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), pick(len(sig) > 0, sig, []os.Signal{os.Interrupt})...)
}
func parseOpts(cmd string, args []string, spec string) (*parsedOpts, int) {
	return parseOptsCore(cmd, args, spec, 0, "", nil)
}
func optCmd(cmd, spec string, fn func(*parsedOpts) int) func([]string) int {
	return optCmdEx(cmd, spec, 0, "", fn)
}
func emitIOError(cmd string, err error) int {
	logCLIFailure(cmd, exitError, "error", "io_error", err)
	return emitFailure(cmd, exitError, "error", "io_error", fmt.Sprintf("%s: %v", cmd, err), safeCauseDetails("io_error", errString(err)))
}
func emitIOFailure(cmd, msg string) int {
	return emitIOFailureWithErr(cmd, msg, nil)
}
func emitIOFailureWithErr(cmd, msg string, err error) int {
	logCLIFailure(cmd, exitError, "error", "io_error", err)
	var det any
	if err != nil {
		det = safeCauseDetails("io_error", err.Error())
	}
	return emitFailure(cmd, exitError, "error", "io_error", cmp.Or(msg, "local input/output error; check file accessibility"), det)
}
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
func emitCancelled(cmd string) int {
	return emitFailure(cmd, exitInterrupted, "interrupted", "cancelled", "cancelled", nil)
}
func emitStatus(code int, cmd, status, comp string, ev *string, lim []string, det any) int {
	return emitResult(code, commandResult{Command: cmd, Status: status, Completeness: comp, EvidenceDir: ev, Limitations: lim, Details: det})
}
func emitOK(cmd, status string, det any) int {
	return emitStatus(exitOK, cmd, status, "complete", nil, []string{}, det)
}
func okOrErr(cmd, status string, det any, err error, cfg cmdErrCfg) int {
	if err != nil {
		return emitCmdError(cmd, err, cfg)
	}
	return emitOK(cmd, status, det)
}
func okOrIO(cmd, status string, det any, err error) int {
	if err != nil {
		return emitIOError(cmd, err)
	}
	return emitOK(cmd, status, det)
}
func emitJSONOut(label string, v any, okCode int) int {
	if err := writeJSONLine(os.Stdout, v); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "encode %s: %v\n", label, err)
		return exitError
	}
	return okCode
}
func optCmdEx(cmd, spec string, maxArgs int, ioMsg string, fn func(*parsedOpts) int) func([]string) int {
	return func(args []string) int {
		if a, code := parseOptsCore(cmd, args, spec, maxArgs, ioMsg, nil); code >= 0 {
			return code
		} else {
			return fn(a)
		}
	}
}
func prepCmd(cmd, spec string, cfg cmdErrCfg, fn func(context.Context, *parsedOpts) (map[string]any, error)) func([]string) int {
	return optCmdEx(cmd, spec, 0, pick(cfg.catchOSError && cfg.label != "", cfg.label+": io_error", ""), func(a *parsedOpts) int {
		return runProvisioned(cmd, cfg, func(ctx context.Context) (map[string]any, error) { return fn(ctx, a) })
	})
}
func sub(cmd, list string, h map[string]func([]string) int) func([]string) int {
	return func(args []string) int {
		if len(args) == 0 {
			return emitArgumentError(cmd, "expected subcommand: "+list)
		}
		if isHelpArg(args[0]) {
			_, _ = fmt.Fprintf(os.Stdout, "usage: inferyard %s <%s> [options]\n", cmd, list)
			return exitOK
		}
		if fn, ok := h[args[0]]; ok {
			return fn(args[1:])
		}
		return emitArgumentError(cmd, "unknown subcommand: "+args[0])
	}
}

type argCheck struct {
	bad bool
	msg string
}

func checkArgs(cmd string, cs ...argCheck) int {
	for _, c := range cs {
		if c.bad {
			return emitArgumentError(cmd, c.msg)
		}
	}
	return -1
}

func run(args []string) int {
	cleanupLog := initCLILogging()
	defer cleanupLog()
	if len(args) == 0 || isHelpArg(args[0]) || args[0] == "help" {
		_, _ = fmt.Fprintln(os.Stdout, "InferYard CLI (Go core)\nusage: inferyard [--version | --versions | --schema <name> | <command> ...]\ncommands: init, bundles, progress, device-check, memory-check, catalogue, catalog, config, auth, submit, feedback, plan, probe, run, resume, verify, agent-bench, report, compare, compare-engines, compare-plan, assets, service, serve, launch, tune, model, runtime, engine, ext, matrix, clean, doctor, update, mcp")
		return exitOK
	}
	if h, ok := commandHandlers[args[0]]; ok {
		if !hasHelpFlag(args[1:]) {
			ensureExtensionsLoaded(args[0])
		}
		return h(args[1:])
	}
	if name, ok := strings.CutPrefix(args[0], "--schema="); ok {
		return runSchema([]string{name})
	}
	return emitArgumentError(args[0], "unsupported command: "+args[0])
}
func runVersion(_ []string) int {
	_, _ = fmt.Fprintf(os.Stdout, "inferyard %s source=%s\n", effectiveVersion(), detectCurrentInstallInfo().ManagedBy)
	return exitOK
}
func runSchema(args []string) int {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return emitArgumentError("--schema", "expected exactly one schema name")
	}
	if raw, err := schemas.RawBytes(strings.TrimSpace(args[0])); err != nil {
		return emitArgumentError("--schema", err.Error())
	} else if _, err := os.Stdout.Write(raw); err != nil {
		return emitIOError("--schema", err)
	}
	return exitOK
}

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
	ctx                                                                  context.Context
	label, successStatus                                                 string
	includeCause, dedupeCause, catchOSError, rawIOStderr, unknownBlocked bool
}
type stringSliceFlag []string

func (s *stringSliceFlag) String() string     { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error { *s = append(*s, v); return nil }

type intSliceFlag []int

func (s *intSliceFlag) String() string { return fmt.Sprint([]int(*s)) }
func (s *intSliceFlag) Set(raw string) error {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("invalid integer %q", raw)
	}
	*s = append(*s, n)
	return nil
}

func safeReason(raw, fallback string) string {
	if len(raw) < 2 || strings.Contains(raw, "://") || strings.Contains(raw, "..") || strings.ContainsAny(raw, "/\\@\r\n\t") || redaction.RedactSensitiveText(raw) != raw {
		return fallback
	}
	for i := range len(raw) {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return fallback
		}
	}
	if len(raw) <= 128 && safeStructuredReasonRE.MatchString(raw) {
		return raw
	}
	if p, _, ok := strings.Cut(raw, ":"); ok && len(p) >= 2 && len(p) <= 64 && strings.ContainsRune(p, '_') && safePrimaryReasonRE.MatchString(p) {
		return p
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

func emitResult(code int, res commandResult) int {
	if res.Limitations == nil {
		res.Limitations = []string{}
	}
	if det, ok := res.Details.(map[string]any); ok || res.Details == nil {
		lims := make([]any, len(res.Limitations))
		for i, l := range res.Limitations {
			lims[i] = l
		}
		if raw, err := canonicaljson.MarshalCompact(map[string]any{
			"command": res.Command, "status": res.Status, "completeness": res.Completeness,
			"run_id": derefStr(res.RunID), "evidence_dir": derefStr(res.EvidenceDir), "limitations": lims, "details": pick[any](ok, det, nil),
		}); err == nil {
			if !bytes.HasSuffix(raw, []byte{'\n'}) {
				raw = append(raw, '\n')
			}
			if _, err := os.Stdout.Write(raw); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "write result: %v\n", err)
				return exitError
			}
			return code
		}
	}
	return emitJSONOut("result", res, code)
}

func emitFailure(cmd string, code int, status, lim, stderrMsg string, det any) int {
	if stderrMsg != "" {
		_, _ = fmt.Fprintln(os.Stderr, stderrMsg)
	}
	return emitStatus(code, cmd, status, "incomplete", nil, []string{lim}, det)
}
func emitBlocked(cmd, field, reason string) int {
	clean := cmp.Or(strings.TrimSpace(reason), "invalid_input")
	det := map[string]any{"reason": clean}
	if field != "" {
		det["field"] = field
	}
	return emitFailure(cmd, exitBlocked, "blocked", "invalid_input", fmt.Sprintf("%s: %s", field, clean), det)
}
func emitArgumentError(cmd, reason string) int {
	clean := cmp.Or(strings.TrimSpace(reason), "invalid arguments")
	return emitFailure(cmd, exitBlocked, "blocked", "invalid_input", "invalid arguments: "+clean, map[string]any{"reason": clean})
}
func hasHelpFlag(args []string) bool {
	for _, a := range args {
		if a == "--" || isHelpArg(a) {
			return a != "--"
		}
	}
	return false
}

// parsedOpts parses whitespace-delimited tokens: name[/alias][:b|:i|:f|:ss|:is][mods][{enum|...}][=default]
// mods: ! req, % req-nonempty, + noFalse, * explicit-empty(" "), ~ trim, @ preserveLink, $ ResolvePath, # canonicalPath.
type parsedOpts struct {
	fs  *flag.FlagSet
	set map[string]bool
	v   map[string]any
}

func (p *parsedOpts) has(k string) bool    { return p.set[k] }
func (p *parsedOpts) s(k string) string    { return *p.v[k].(*string) }
func (p *parsedOpts) b(k string) bool      { return *p.v[k].(*bool) }
func (p *parsedOpts) i(k string) int       { return *p.v[k].(*int) }
func (p *parsedOpts) f(k string) float64   { return *p.v[k].(*float64) }
func (p *parsedOpts) ss(k string) []string { return []string(*p.v[k].(*stringSliceFlag)) }
func (p *parsedOpts) is(k string) []int    { return []int(*p.v[k].(*intSliceFlag)) }
func (p *parsedOpts) ip(k string) *int     { return pick(p.set[k], p.v[k].(*int), nil) }
func (p *parsedOpts) fp(k string) *float64 { return pick(p.set[k], p.v[k].(*float64), nil) }

func parseOptsCore(cmd string, args []string, spec string, maxArgs int, ioMsg string, onArgErr func(string) int) (*parsedOpts, int) {
	if onArgErr == nil {
		onArgErr = func(msg string) int { return emitArgumentError(cmd, msg) }
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	p := &parsedOpts{fs: fs, set: map[string]bool{}, v: map[string]any{}}
	type rule struct{ name, mods, enum string }
	var rules []rule
	aliasMap := map[string]string{}
	for _, tok := range strings.Fields(spec) {
		lhs, def, _ := strings.Cut(tok, "=")
		lhs, enum, _ := strings.Cut(lhs, "{")
		enum, cut := strings.TrimSuffix(enum, "}"), len(lhs)
		for cut > 0 && strings.ContainsRune("!%+*~@$#", rune(lhs[cut-1])) {
			cut--
		}
		mods, namePart := lhs[cut:], lhs[:cut]
		namePart, typ, _ := strings.Cut(namePart, ":")
		name, alias, _ := strings.Cut(namePart, "/")
		switch typ {
		case "b":
			p.v[name] = fs.Bool(name, def == "true", "")
		case "i":
			v, _ := strconv.Atoi(def)
			p.v[name] = fs.Int(name, v, "")
		case "f":
			v, _ := strconv.ParseFloat(def, 64)
			p.v[name] = fs.Float64(name, v, "")
		case "ss":
			p.v[name] = new(stringSliceFlag)
			fs.Var(p.v[name].(flag.Value), name, "")
		case "is":
			p.v[name] = new(intSliceFlag)
			fs.Var(p.v[name].(flag.Value), name, "")
		default:
			p.v[name] = fs.String(name, def, "")
		}
		if alias != "" {
			aliasMap[alias] = name
			fs.Var(fs.Lookup(name).Value, alias, "")
		}
		rules = append(rules, rule{name, mods, enum})
	}
	fs.SetOutput(io.Discard)
	err := pick[error](hasHelpFlag(args), flag.ErrHelp, nil)
	if err == nil {
		err = fs.Parse(args)
	}
	if errors.Is(err, flag.ErrHelp) {
		fs.SetOutput(os.Stdout)
		_, _ = fmt.Fprintf(os.Stdout, "usage: inferyard %s [options]\n", cmd)
		fs.PrintDefaults()
		return nil, exitOK
	}
	if err != nil {
		return nil, onArgErr(err.Error())
	}
	if maxArgs >= 0 && fs.NArg() > maxArgs {
		return nil, onArgErr("unexpected positional arguments")
	}
	fs.Visit(func(f *flag.Flag) { p.set[cmp.Or(aliasMap[f.Name], f.Name)] = true })
	for _, r := range rules {
		if strings.ContainsRune(r.mods, '+') && p.set[r.name] && !p.b(r.name) {
			return nil, onArgErr("--" + r.name + " does not accept false")
		}
		if strings.ContainsRune(r.mods, '!') && !p.set[r.name] {
			return nil, onArgErr("--" + r.name + " is required")
		}
	}
	for _, r := range rules {
		sp, ok := p.v[r.name].(*string)
		if !ok {
			continue
		}
		if strings.ContainsRune(r.mods, '~') {
			*sp = strings.TrimSpace(*sp)
		}
		if r.enum != "" && (p.set[r.name] || *sp != "") && !slices.Contains(strings.Split(r.enum, "|"), *sp) {
			return nil, onArgErr("invalid --" + r.name + ": " + *sp)
		}
		if strings.ContainsRune(r.mods, '*') && p.set[r.name] && *sp == "" {
			*sp = " "
		}
		if strings.ContainsRune(r.mods, '#') {
			*sp = canonicalPath(*sp)
		} else if p.set[r.name] || strings.ContainsRune(r.mods, '!') {
			if fn := pick(strings.ContainsRune(r.mods, '@'), evidence.AbsolutePreserveLinks, pick(strings.ContainsRune(r.mods, '$'), evidence.ResolvePath, nil)); fn != nil {
				if v, err := fn(*sp); err != nil {
					return nil, emitIOFailure(cmd, ioMsg)
				} else {
					*sp = v
				}
			}
		}
		if strings.ContainsRune(r.mods, '%') && *sp == "" {
			return nil, onArgErr("--" + r.name + " is required")
		}
	}
	return p, -1
}

func canonicalPath(raw string) string {
	if raw == "" {
		return ""
	}
	if r, err := evidence.ResolvePath(raw); err == nil && r != "" {
		return r
	}
	if abs, err := filepath.Abs(raw); err == nil {
		return abs
	}
	return filepath.Clean(raw)
}
func preserveLinkPaths(raws []string) ([]string, error) {
	if len(raws) == 0 {
		return nil, nil
	}
	out := make([]string, len(raws))
	for i, raw := range raws {
		v, err := evidence.AbsolutePreserveLinks(raw)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}
func isSubpath(p, base string) bool {
	rel, err := filepath.Rel(base, p)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}
func isOSError(err error) bool {
	var (
		pe *os.PathError
		le *os.LinkError
		se *os.SyscallError
	)
	return errors.As(err, &pe) || errors.As(err, &le) || errors.As(err, &se) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrExist)
}

func emitCmdError(cmd string, err error, cfg cmdErrCfg) int {
	var (
		pe     *provisioning.PreparationError
		cpe    *config.PreparationError
		catDet catalog.PreparationErrorDetailer
		uf     *evidence.UnsupportedFormatError
		auf    *analysis.UnsupportedFormatError
		ce     *evidence.ContractError // alias of bundles.ContractError
		pfe    *evidence.PreflightError
		hl     *hostlock.Error
		ee     *evidence.EvidenceError
		aee    *analysis.EvidenceError
	)
	switch {
	case errors.As(err, &pe):
	case errors.As(err, &cpe):
		pe = provisioning.NewPrepError(cpe.Reason, cpe.Code, nil)
	case errors.As(err, &catDet):
		pe = provisioning.NewPrepError(catDet.PreparationReason(), catDet.PreparationCode(), catDet.PreparationDetails())
	}
	canceled := errors.Is(err, context.Canceled) || (cfg.ctx != nil && errors.Is(cfg.ctx.Err(), context.Canceled))
	switch {
	case pe != nil && (pe.Code == exitInterrupted || !canceled):
		code, reason, suf := cmp.Or(pe.Code, exitBlocked), cmp.Or(strings.TrimSpace(pe.Reason), "invalid_input"), ""
		if cfg.includeCause && pe.Details != nil {
			if c := stringField(pe.Details, "failure_cause"); c != "" && (!cfg.dedupeCause || c != reason) {
				suf = " (" + c + ")"
			}
		}
		status := cmp.Or(map[int]string{exitInterrupted: "interrupted", exitBlocked: "blocked"}[code], "error")
		logCLIFailure(cmd, code, status, reason, err)
		return emitFailure(cmd, code, status,
			reason, fmt.Sprintf("%s: %s%s", cmp.Or(cfg.label, "preparation failed"), reason, suf), pick[any](pe.Details != nil, pe.Details, nil))
	case canceled:
		logCLIFailure(cmd, exitInterrupted, "interrupted", "cancelled", err)
		return emitCancelled(cmd)
	case errors.As(err, &uf):
		logCLIFailure(cmd, exitBlocked, "blocked", "unsupported_format", err)
		sup := pick[any](cfg.rawIOStderr,
			pick[any](len(uf.SupportedLabels) > 0, uf.SupportedLabels, pick[any](len(uf.SupportedVersions) > 0, uf.SupportedVersions, []int{})),
			pick[any](len(uf.SupportedVersions) > 0, uf.SupportedVersions, pick[any](len(uf.SupportedLabels) > 0, uf.SupportedLabels, []int{})))
		return emitFailure(cmd, exitBlocked, "blocked", "unsupported_format",
			pick(cfg.rawIOStderr, fmt.Sprintf("%s: %s", cmd, uf.Error()), "unsupported_format; use the original project for historical data"),
			map[string]any{"artifact": uf.Artifact, "saved_version": uf.SavedVersion, "supported_versions": sup})
	case errors.As(err, &auf):
		logCLIFailure(cmd, exitBlocked, "blocked", "unsupported_format", err)
		return emitFailure(cmd, exitBlocked, "blocked", "unsupported_format", fmt.Sprintf("%s: %s", cmd, auf.Error()),
			map[string]any{"artifact": auf.Artifact, "saved_version": auf.Found, "supported_versions": pick[any](auf.Supported != nil, auf.Supported, []any{})})
	case errors.As(err, &ce):
		logCLIFailure(cmd, exitBlocked, "blocked", "invalid_input", err)
		return emitFailure(cmd, exitBlocked, "blocked", "invalid_input", redaction.RedactSensitiveText(ce.Error()),
			map[string]any{"field": ce.Field, "reason": cmp.Or(redaction.RedactSensitiveText(strings.TrimSpace(ce.Reason)), "invalid_input")})
	case errors.As(err, &pfe):
		code := safeReason(cmp.Or(pfe.Code, pfe.Message), "preflight_blocked")
		logCLIFailure(cmd, exitBlocked, "blocked", code, err)
		return emitFailure(cmd, exitBlocked, "blocked", code,
			pick(code == "windows_phase2_live_not_supported", "Windows live experiments are not supported yet", "preflight blocked; verify configuration, identity and service readiness"),
			safeCauseDetails(code, cmp.Or(pfe.Message, pfe.Error())))
	case errors.As(err, &hl):
		code := safeReason(cmp.Or(hl.Code, hl.Message), "preflight_blocked")
		logCLIFailure(cmd, exitBlocked, "blocked", code, err)
		return emitFailure(cmd, exitBlocked, "blocked", code,
			"preflight blocked; verify configuration, identity and service readiness",
			safeCauseDetails(code, cmp.Or(hl.Message, hl.Error())))
	case errors.As(err, &ee):
		code := safeReason(cmp.Or(ee.Code, ee.Message), "evidence_error")
		logCLIFailure(cmd, exitError, "error", code, err)
		return emitFailure(cmd, exitError, "error", code, "evidence integrity or storage error",
			safeCauseDetails(code, cmp.Or(ee.Message, ee.Error())))
	case errors.As(err, &aee):
		code := safeReason(aee.Code, "evidence_error")
		logCLIFailure(cmd, exitError, "error", code, err)
		return emitFailure(cmd, exitError, "error", code, "evidence integrity or storage error",
			safeCauseDetails(code, aee.Error()))
	case isOSError(err):
		if cfg.rawIOStderr {
			return emitIOError(cmd, err)
		}
		return emitIOFailureWithErr(cmd, pick(cfg.catchOSError && cfg.label != "", cfg.label+": io_error", ""), err)
	case cfg.unknownBlocked:
		logCLIFailure(cmd, exitBlocked, "blocked", "invalid_input", err)
		return emitBlocked(cmd, cmd, err.Error())
	default:
		det := redaction.RedactSensitiveText(strings.TrimSpace(err.Error()))
		logCLIFailure(cmd, exitError, "error", "tool_internal_error", err)
		return emitFailure(cmd, exitError, "error", "tool_internal_error", "internal tool error: "+det, map[string]any{"detail": det})
	}
}

func runProvisioned(cmd string, cfg cmdErrCfg, fn func(context.Context) (map[string]any, error)) int {
	ctx, stop := signalCtx()
	defer stop()
	if det, err := fn(ctx); err != nil {
		cfg.ctx = ctx
		return emitCmdError(cmd, err, cfg)
	} else {
		return emitOK(cmd, cmp.Or(cfg.successStatus, "prepared"), pick[any](det != nil, det, nil))
	}
}
func emitExecStatus(cmd, ioMsg string, ctx context.Context, err error, code int, status, comp string, ev *string, lim []string, det map[string]any, hasExec bool) int {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || (hasExec && code == exitInterrupted) {
		logCLIFailure(cmd, exitInterrupted, "interrupted", "cancelled", err)
		return emitCancelled(cmd)
	}
	if err != nil || !hasExec {
		return emitIOFailureWithErr(cmd, ioMsg, cmp.Or(err, errors.New("execution produced no result")))
	}
	if code != exitOK {
		logCLIFailure(cmd, code, status, strings.Join(lim, ","), err)
	}
	if code == exitError && ioMsg != "" {
		_, _ = fmt.Fprintln(os.Stderr, ioMsg)
	}
	return emitStatus(code, cmd, status, comp, ev, lim, det)
}
func parseTransferTimeout(sec float64) time.Duration {
	if math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 {
		return -1
	}
	return max(time.Duration(min(sec, 1e9)*float64(time.Second)), time.Nanosecond)
}
func progressEmitterIfEnabled(enabled bool) *provisioning.ProgressEmitter {
	if !enabled {
		return nil
	}
	return provisioning.NewProgressEmitter(os.Stderr, nil)
}
func boolCount(bs ...bool) int {
	n := 0
	for _, b := range bs {
		if b {
			n++
		}
	}
	return n
}
func stringSliceFromAny(v any) []string {
	if ss, ok := v.([]string); ok && ss != nil {
		return ss
	}
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
