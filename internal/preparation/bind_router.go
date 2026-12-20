package preparation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

const (
	bindLocalBindingDef     = "local-engine-binding.v1"
	bindLocalOutputKind     = "local-engine-binding-output.v1"
	bindCommunityOutputKind = "config_binding.v1"
)

var (
	bindStartTicksFn      = platforms.ProcessStartTicks
	bindInspectLiveFn     = platforms.InspectLiveProcess
	bindVerifyListenerFn  = platforms.VerifyTCPListenerOwner
	bindObserveWorkersFn  = platforms.ObserveWorkerTree
	bindRequirePlatformFn = provisioning.RequirePlatform
)

// BindServiceOptions configures BindService, BindLocalService, and BindCommunityService.
type BindServiceOptions struct {
	CandidatePath string
	PID           int
	Endpoint      string
	OutDir        string
	MLXStateDir   string
}

// BindService loads the candidate config (preserving symlink/.. traversal semantics)
// and dispatches to BindLocalService for local-engine-config.v1 or BindCommunityService otherwise.
func BindService(ctx context.Context, opts BindServiceOptions) (map[string]any, error) {
	if err := bindCheckCtx(ctx); err != nil {
		return nil, err
	}
	loaded, err := bindLoadCandidate(opts.CandidatePath)
	if err != nil {
		return nil, err
	}
	if config.IsLocalConfig(loaded.Config) {
		return bindLocalServiceLoaded(ctx, opts, loaded)
	}
	return bindCommunityServiceLoaded(ctx, opts, loaded)
}

func bindCheckCtx(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func bindLoadCandidate(candidatePath string) (*config.LoadedConfig, error) {
	if candidatePath == "" {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	loaded, err := config.LoadConfigWithBundle(candidatePath)
	if err != nil {
		return nil, bindNormalizeError(err)
	}
	return loaded, nil
}

func bindNormalizeError(err error) error {
	var cPrep *config.PreparationError
	if errors.As(err, &cPrep) {
		return provisioning.NewPrepError(cPrep.Reason, cPrep.Code, nil)
	}
	return err
}

func bindValidateNewOutPath(outDir, candidatePath string) (string, error) {
	if outDir == "" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	absOut, err := evidence.AbsolutePreserveLinks(outDir)
	if err != nil {
		return "", bindMapPathErr(err)
	}
	if _, lErr := os.Lstat(absOut); lErr == nil {
		return "", provisioning.NewPrepError("output_exists", 2, nil)
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", bindMapPathErr(lErr)
	}
	parent, base := bindSplitRawParentBase(absOut)
	if base == "" || base == "." || base == ".." {
		return "", provisioning.NewPrepError("output_exists", 2, nil)
	}
	parentResolved, err := evidence.ResolvePathStrict(parent)
	if err != nil {
		return "", bindMapPathErr(err)
	}
	pInfo, err := os.Stat(parentResolved)
	if err != nil {
		return "", bindMapPathErr(err)
	}
	if !pInfo.IsDir() {
		return "", provisioning.NewPrepError("output_exists", 2, nil)
	}
	outPath := filepath.Join(parentResolved, base)
	if candidatePath != "" {
		if candResolved, rErr := evidence.ResolvePath(candidatePath); rErr == nil {
			if err := bindCheckCandidateNotInOut(candResolved, outPath); err != nil {
				return "", err
			}
		}
	}
	return outPath, nil
}

func bindCheckCandidateNotInOut(candidateResolved, outPath string) error {
	if candidateResolved != "" && bindIsRelativeTo(candidateResolved, outPath) {
		return provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return nil
}

func bindMapPathErr(err error) error {
	if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return provisioning.NewPrepError("output_exists", 2, nil)
	}
	return err
}

// bindSplitRawParentBase splits a path into (parent, base) without lexical cleaning,
// using os.IsPathSeparator so symlink/.. segments in parent are preserved.
func bindSplitRawParentBase(p string) (string, string) {
	vol := filepath.VolumeName(p)
	trimmed := p
	for len(trimmed) > len(vol)+1 && os.IsPathSeparator(trimmed[len(trimmed)-1]) {
		trimmed = trimmed[:len(trimmed)-1]
	}
	lastSep := -1
	for i := len(trimmed) - 1; i >= len(vol); i-- {
		if os.IsPathSeparator(trimmed[i]) {
			lastSep = i
			break
		}
	}
	if lastSep < len(vol) {
		if vol != "" {
			return vol, trimmed[len(vol):]
		}
		return ".", trimmed
	}
	base := trimmed[lastSep+1:]
	parent := trimmed[:lastSep]
	if parent == "" || parent == vol {
		parent = trimmed[:lastSep+1]
	}
	return parent, base
}

func bindIsRelativeTo(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func bindParseEndpointHostPort(rawURL string) (string, int, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", 0, &evidence.ContractError{
			Field:  "config.endpoint.url",
			Reason: "requires a loopback origin without credentials",
		}
	}
	host := strings.ToLower(parsed.Hostname())
	port := 80
	if strings.EqualFold(parsed.Scheme, "https") {
		port = 443
	}
	if ps := parsed.Port(); ps != "" {
		p, pErr := strconv.Atoi(ps)
		if pErr != nil || p < 1 || p > 65535 {
			return "", 0, &evidence.ContractError{
				Field:  "config.endpoint.url",
				Reason: "requires a loopback origin without credentials",
			}
		}
		port = p
	}
	return host, port, nil
}

func bindServiceOrigin(rawURL string) (string, string, int, error) {
	host, port, err := bindParseEndpointHostPort(rawURL)
	if err != nil {
		return "", "", 0, err
	}
	if host != "localhost" {
		return rawURL, host, port, nil
	}
	addrs, lErr := net.LookupHost("localhost")
	if lErr != nil || len(addrs) == 0 {
		return "", "", 0, &evidence.PreflightError{Code: "localhost_resolved_outside_loopback"}
	}
	sort.Strings(addrs)
	selected := ""
	for _, raw := range addrs {
		ip, pErr := netip.ParseAddr(raw)
		if pErr != nil || ip.Zone() != "" || !ip.IsLoopback() {
			continue
		}
		if ip.String() == "127.0.0.1" {
			return rawURL, "127.0.0.1", port, nil
		}
		if selected == "" {
			selected = ip.String()
		}
	}
	if selected == "" {
		return "", "", 0, &evidence.PreflightError{Code: "localhost_resolved_outside_loopback"}
	}
	return rawURL, selected, port, nil
}

func bindVerifyRenderedTOML(rendered, outDir string, expected map[string]any) error {
	parsed, err := config.ParseTOML([]byte(rendered), "config", "invalid UTF-8 TOML syntax")
	if err != nil {
		return provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	normalized, err := config.NormalizeConfig(parsed, outDir)
	if err != nil || !evidence.ValuesEqual(normalized, expected) {
		return provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	return nil
}

func bindVerifyWrittenTOML(configPath string, expected map[string]any) error {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	return bindVerifyRenderedTOML(string(raw), filepath.Dir(configPath), expected)
}

func bindWriteAtomicBytes(dir, finalName string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, "."+finalName+".*.tmp")
	if err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	tmpPath := tmp.Name()
	tmpBase := filepath.Base(tmpPath)
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return "", err
		}
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := provisioning.PublishFile(dir, tmpBase, finalName); err != nil {
		return "", err
	}
	cleanup = false
	return filepath.Join(dir, finalName), nil
}

func bindWritePrettyJSON(dir, finalName string, value any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return "", err
	}
	return bindWriteAtomicBytes(dir, finalName, buf.Bytes())
}

func bindFinishOutput(dir, kind string, details map[string]any) (map[string]any, error) {
	doc := make(map[string]any, len(details)+2)
	doc["kind"] = kind
	doc["schema_version"] = int64(config.SchemaVersion)
	for k, v := range details {
		doc[k] = v
	}
	if _, err := bindWritePrettyJSON(dir, "preparation.json", doc); err != nil {
		return nil, err
	}
	return details, nil
}

func bindIsStrataFamily(family string) bool  { return isStrataFamily(family) }
func bindStrVal(v any) string                { s, _ := v.(string); return s }
func bindAsMap(v any) (map[string]any, bool) { m, ok := v.(map[string]any); return m, ok && m != nil }

func bindInt64Val(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func bindMapToStrings(v any) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...), true
	case []any:
		out := make([]string, len(x))
		for i, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out[i] = s
		}
		return out, true
	default:
		return nil, false
	}
}

func bindStringsToAny(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}

func bindDeepCopyAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return bindDeepCopyMap(x)
	case map[string]string:
		out := make(map[string]string, len(x))
		for k, val := range x {
			out[k] = val
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = bindDeepCopyAny(item)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	default:
		return v
	}
}

func bindDeepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = bindDeepCopyAny(v)
	}
	return out
}
