package preparation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

// CreateCandidateOptions configures CreateCandidate, CreateLocalCandidates, and
// CreateCommunityCandidate, covering all `inferyard config create` flags.
type CreateCandidateOptions struct {
	Workspace         string
	Preflight         string
	Model             string
	Engine            string
	RuntimeReceipt    string
	Installation      string
	Profile           string
	Bundle            string
	Bundles           []string
	Out               string
	Outs              []string
	Results           string
	ServedModel       string
	Port              *int
	ContextSize       *int
	MaxTokens         *int
	TimeoutSeconds    *float64
	Temperature       *float64
	ReasoningMode     string
	ReasoningEffort   string
	PromptCache       string
	ServicePID        *int
	Endpoint          string
	ExtraArgs         []string
	ModelRepo         string
	ModelRevision     string
	ModelSourceRecord string
	MLXStateDir       string

	// Optional environment/test overrides (zero values use live host probes).
	System        string
	Arch          string
	DarwinNoMetal *bool
	EnvSnapshot   func(ctx context.Context) (map[string]any, error)
	HardwareProbe func(ctx context.Context, diskPath string) (map[string]any, error)
	GPUProbe      func(ctx context.Context, system string) map[string]any
	NVIDIAProbe   func(ctx context.Context) map[string]any
	AMDProbe      func(ctx context.Context, system string) map[string]any
	ProcessProbe  func(pid int) (platforms.LiveProcessSnapshot, error)
	VersionProbe  func(ctx context.Context, exe string, timeout time.Duration) (string, string, error)
}

func candCheckCtx(ctx context.Context) error {
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}

func candPlatformPair(opts CreateCandidateOptions) provisioning.PlatformPair {
	cur := provisioning.NativePlatform()
	if opts.System != "" {
		cur.System = normalizeHostOS(opts.System)
	}
	if opts.Arch != "" {
		switch strings.ToLower(strings.TrimSpace(opts.Arch)) {
		case "amd64", "x86_64", "x64":
			cur.Arch = "x64"
		case "arm64", "aarch64":
			cur.Arch = "arm64"
		default:
			cur.Arch = strings.TrimSpace(opts.Arch)
		}
	}
	return cur
}

func candRequirePlatform(opts CreateCandidateOptions, allowed ...provisioning.PlatformPair) (provisioning.PlatformPair, error) {
	cur := candPlatformPair(opts)
	for _, item := range allowed {
		if cur == item {
			return cur, nil
		}
	}
	return cur, provisioning.NewPrepError("unsupported_platform", 2, nil)
}

func candEffectivePort(opts CreateCandidateOptions) (int, error) {
	if opts.Endpoint != "" {
		if err := config.ValidateEndpoint(opts.Endpoint); err != nil {
			return 0, provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	if opts.Port != nil {
		return validatePort(opts.Port)
	}
	if opts.Endpoint != "" {
		if parsed, err := url.Parse(opts.Endpoint); err == nil && parsed.Port() != "" {
			if p, pErr := strconv.Atoi(parsed.Port()); pErr == nil && p >= 1 && p <= 65535 {
				return p, nil
			}
		}
	}
	return DefaultServePort, nil
}

func candEffectiveReasoningMode(opts CreateCandidateOptions) (string, error) {
	if opts.ReasoningMode != "" && opts.ReasoningEffort != "" && opts.ReasoningMode != opts.ReasoningEffort {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.ReasoningMode != "" {
		return opts.ReasoningMode, nil
	}
	return opts.ReasoningEffort, nil
}

func candValidateNewPath(rawOut string, inputs []string) (string, error) {
	if rawOut == "" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	absOut, err := evidence.AbsolutePreserveLinks(rawOut)
	if err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	if _, lErr := os.Lstat(absOut); lErr == nil {
		return "", provisioning.NewPrepError("output_exists", 2, nil)
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	parent, base := splitRawParentBase(absOut)
	if base == "" || base == "." || base == ".." {
		return "", provisioning.NewPrepError("output_exists", 2, nil)
	}
	resolvedParent, err := evidence.ResolvePathStrict(parent)
	if err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	if !isDir(resolvedParent) {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	resolved := filepath.Join(resolvedParent, base)
	for _, src := range inputs {
		if src == "" {
			continue
		}
		resSrc, rErr := evidence.ResolvePath(src)
		if rErr != nil {
			continue
		}
		if isRelativeTo(resSrc, resolved) {
			return "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	return resolved, nil
}

type candOutputDir struct {
	path     string
	root     *os.Root
	rootInfo os.FileInfo
}

func candMapOutputErr(err error) error {
	if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return provisioning.NewPrepError("output_exists", 2, nil)
	}
	return err
}

func candOpenNewDir(rawOut string, inputs []string) (*candOutputDir, error) {
	if _, err := candValidateNewPath(rawOut, inputs); err != nil {
		return nil, err
	}
	created, err := provisioning.OpenOutputDirectory(rawOut, false, nil)
	if err != nil {
		return nil, err
	}
	lInfo, err := os.Lstat(created)
	if err != nil {
		return nil, candMapOutputErr(err)
	}
	if lInfo.Mode()&os.ModeSymlink != 0 || !lInfo.IsDir() {
		return nil, provisioning.NewPrepError("output_exists", 2, nil)
	}
	root, err := os.OpenRoot(created)
	if err != nil {
		return nil, candMapOutputErr(err)
	}
	rInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(lInfo, rInfo) {
		_ = root.Close()
		if err != nil {
			return nil, candMapOutputErr(err)
		}
		return nil, provisioning.NewPrepError("output_exists", 2, nil)
	}
	return &candOutputDir{path: created, root: root, rootInfo: rInfo}, nil
}

func (d *candOutputDir) close() {
	if d != nil && d.root != nil {
		_ = d.root.Close()
		d.root = nil
	}
}

func (d *candOutputDir) verifyIdentity() error {
	lInfo, err := os.Lstat(d.path)
	if err != nil {
		return candMapOutputErr(err)
	}
	if lInfo.Mode()&os.ModeSymlink != 0 || !lInfo.IsDir() || !os.SameFile(lInfo, d.rootInfo) {
		return provisioning.NewPrepError("output_exists", 2, nil)
	}
	return nil
}

func (d *candOutputDir) mkdir(name string) (string, error) {
	if err := d.verifyIdentity(); err != nil {
		return "", err
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if err := d.root.Mkdir(name, 0o755); err != nil {
		return "", candMapOutputErr(err)
	}
	return filepath.Join(d.path, name), d.verifyIdentity()
}

func (d *candOutputDir) writeFile(name string, data []byte) (string, error) {
	if err := d.verifyIdentity(); err != nil {
		return "", err
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	f, err := d.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", candMapOutputErr(err)
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cErr := f.Close(); err == nil {
		err = cErr
	}
	if err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	return filepath.Join(d.path, name), d.verifyIdentity()
}

func (d *candOutputDir) writeJSON(name string, value any) (string, error) {
	raw, err := candFormatIndentedJSON(value)
	if err != nil {
		return "", err
	}
	return d.writeFile(name, raw)
}

func (d *candOutputDir) finish(name, kind string, details map[string]any) (map[string]any, error) {
	doc := make(map[string]any, len(details)+2)
	doc["kind"] = kind
	doc["schema_version"] = int64(SchemaVersion)
	for k, v := range details {
		doc[k] = v
	}
	if _, err := d.writeJSON(name, doc); err != nil {
		return nil, err
	}
	return details, nil
}

func candBaseDetails(outPath string) map[string]any {
	return map[string]any{
		"out":                 outPath,
		"model_requests_sent": int64(0),
		"ready_to_run":        false,
	}
}

func candFormatIndentedJSON(value any) ([]byte, error) {
	compact, err := canonicaljson.Marshal(value, canonicaljson.Options{})
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, compact, "", "  "); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}
