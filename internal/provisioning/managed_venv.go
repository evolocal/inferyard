package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"inferyard/internal/engines"
	"inferyard/internal/evidence"
)

const (
	defaultUVVenvTimeout    = 300 * time.Second
	defaultUVInstallTimeout = 1800 * time.Second
)

// ManagedVenvOptions configures PrepareManagedVenv (`engine prepare-venv`).
type ManagedVenvOptions struct {
	OutDir         string
	Family         string
	Packages       []string
	WheelURLs      []string
	Python         string // default "3.12"
	Version        string
	ReleaseID      string
	BuildID        string
	SourceURL      string
	ProxyOrigin    string
	Upgrade        bool
	UVPath         string
	UVTimeout      time.Duration
	ProgressStream io.Writer
	OnProgress     ProgressCallback
	Emitter        *ProgressEmitter
}

func miseUVCandidates(exe string) []string {
	var dirs []string
	if dataDir := strings.TrimSpace(os.Getenv("MISE_DATA_DIR")); dataDir != "" {
		dirs = append(dirs, filepath.Join(dataDir, "shims"))
	} else {
		if runtime.GOOS == "windows" {
			if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
				dirs = append(dirs, filepath.Join(localAppData, "mise", "shims"))
			}
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			dirs = append(dirs, filepath.Join(home, ".local", "share", "mise", "shims"))
		}
	}
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		out = append(out, filepath.Join(dir, exe))
	}
	return out
}

func probeWorkingUV(cand string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, cand, "--version").Output()
	if err != nil {
		return false
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	return len(fields) >= 2 && (strings.EqualFold(fields[0], "uv") || strings.EqualFold(fields[0], "uv.exe"))
}

// FindUV locates a usable `uv` binary in INFERYARD_UV_DIR, user bin dirs, PATH, INFERYARD_TOOLS_DIR, or mise shims.
func FindUV() string {
	isWin := runtime.GOOS == "windows"
	exe := "uv"
	if isWin {
		exe = "uv.exe"
	}
	var cands []string
	if uvDir := os.Getenv("INFERYARD_UV_DIR"); uvDir != "" {
		cands = append(cands, filepath.Join(uvDir, exe))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands,
			filepath.Join(home, ".local", "share", "inferyard", "bin", exe),
			filepath.Join(home, ".local", "bin", exe),
		)
	}
	if found, err := exec.LookPath("uv"); err == nil && found != "" {
		cands = append(cands, found)
	}
	if toolsDir := strings.TrimSpace(os.Getenv("INFERYARD_TOOLS_DIR")); toolsDir != "" {
		cands = append(cands, filepath.Join(toolsDir, exe))
	}
	seen := map[string]bool{}
	check := func(cand string, verify bool) bool {
		key := cand
		if isWin {
			key = strings.ToLower(cand)
		}
		if seen[key] {
			return false
		}
		seen[key] = true
		info, err := os.Stat(cand)
		if err != nil || !info.Mode().IsRegular() || (!isWin && info.Mode().Perm()&0o111 == 0) {
			return false
		}
		return !verify || probeWorkingUV(cand)
	}
	for _, cand := range cands {
		if check(cand, false) {
			return cand
		}
	}
	for _, cand := range miseUVCandidates(exe) {
		if check(cand, true) {
			return cand
		}
	}
	return ""
}

func managedVenvPython(venvDir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venvDir, "Scripts", "python.exe")
	}
	return filepath.Join(venvDir, "bin", "python3")
}

// ValidateManagedVenvTarget ensures unitDir is a non-symlink managed venv directory for expectedFamily.
func ValidateManagedVenvTarget(unitDir, expectedFamily string) error {
	if expectedFamily == "" {
		return errors.New("family is required for managed_venv upgrade")
	}
	info, err := os.Lstat(unitDir)
	if err != nil || isLinkedInfo(info) || !info.IsDir() {
		return errors.New("managed_venv directory is missing or symlinked")
	}
	doc := readJSONDictNoSymlink(filepath.Join(unitDir, "installation.json"))
	if doc == nil {
		return errors.New("managed_venv installation.json not found or invalid")
	}
	if fam, _ := doc["family"].(string); strings.TrimSpace(fam) != expectedFamily {
		return errors.New("managed_venv family mismatch")
	}
	venvDir := filepath.Join(unitDir, "venv")
	if !isRegularDir(venvDir) {
		return errors.New("managed_venv directory is missing or symlinked")
	}
	unitReal, err := evidence.ResolvePathStrict(unitDir)
	if err != nil {
		return errors.New("managed_venv directory is missing or symlinked")
	}
	venvPy := managedVenvPython(venvDir)
	if pyInfo, err := os.Stat(venvPy); err != nil || !pyInfo.Mode().IsRegular() {
		return errors.New("managed_venv python is missing or outside engine directory")
	}
	if parentReal, err := evidence.ResolvePathStrict(filepath.Dir(venvPy)); err != nil || !isRelativeTo(parentReal, unitReal) {
		return errors.New("managed_venv python is missing or outside engine directory")
	}
	return nil
}

func readJSONDictNoSymlink(p string) map[string]any {
	if !isRegularFile(p) {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	return doc
}

func cleanVenvSpecs(raw []string) ([]string, error) {
	specs := make([]string, 0, len(raw))
	for _, item := range raw {
		if strings.ContainsAny(item, "\x00\r\n") {
			return nil, NewPrepError("invalid_input", 2, nil)
		}
		text := strings.TrimSpace(item)
		if text == "" {
			continue
		}
		if strings.HasPrefix(text, "-") {
			return nil, NewPrepError("invalid_input", 2, nil)
		}
		specs = append(specs, text)
	}
	return specs, nil
}

func refreshInstallationVersion(destDir, family, fallback string) string {
	instPath := filepath.Join(destDir, "installation.json")
	if !isRegularFile(instPath) {
		return ""
	}
	resolved := readVenvPackageVersion(filepath.Join(destDir, "venv"), family)
	if resolved == "" {
		resolved = strings.TrimSpace(fallback)
	}
	if resolved == "" {
		return ""
	}
	if doc := readJSONDictNoSymlink(instPath); doc != nil {
		doc["version"] = resolved
		if raw, err := marshalIndentedJSON(doc); err == nil {
			_ = atomicWriteFile(instPath, raw, ".installation.json.")
		}
	}
	return resolved
}

func fallbackReceiptField(value string, receipt map[string]any, key string) string {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		return trimmed
	}
	if receipt != nil {
		if s, ok := receipt[key].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func runUVCommand(ctx context.Context, uvBin string, args, env []string, timeout time.Duration, quietStdout bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, uvBin, args...)
	cmd.Env, cmd.Stdin, cmd.WaitDelay = env, nil, 200*time.Millisecond
	if quietStdout {
		cmd.Stdout = io.Discard
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": "uv_timeout"})
		}
		code := 1
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			code = exitErr.ExitCode()
		}
		return NewPrepError("engine_install_failed", 2, map[string]any{
			"failure_cause": extractSubprocessError(stderrBuf.Bytes(), code),
		})
	}
	return nil
}

func prepareVenvTargetDir(opts ManagedVenvOptions, family string) (target, createdRoot string, existing map[string]any, err error) {
	if opts.Upgrade {
		if err := ValidateManagedVenvTarget(opts.OutDir, family); err != nil {
			return "", "", nil, NewPrepError("invalid_input", 2, map[string]any{"failure_cause": err.Error()})
		}
		target, err = evidence.ResolvePathStrict(opts.OutDir)
		if err != nil {
			return "", "", nil, diskErr(err)
		}
		return target, "", ReadManagedEngineReceipt(target), nil
	}
	absTarget, err := evidence.AbsolutePreserveLinks(opts.OutDir)
	if err != nil {
		return "", "", nil, diskErr(err)
	}
	if info, lErr := os.Lstat(absTarget); lErr == nil && isLinkedInfo(info) {
		return "", "", nil, NewPrepError("unsafe_output_path", 2, nil)
	} else if errors.Is(lErr, os.ErrNotExist) {
		if mErr := os.MkdirAll(filepath.Dir(absTarget), 0o755); mErr != nil {
			return "", "", nil, diskErr(mErr)
		}
	}
	if target, err = validateNewPath(opts.OutDir, nil); err != nil {
		return "", "", nil, err
	}
	if err := os.Mkdir(target, 0o700); err != nil {
		return "", "", nil, mapOutputTreeErr(err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(target, 0o700)
	}
	return target, target, nil, nil
}

type managedVenvPlan struct {
	opts           ManagedVenvOptions
	family         string
	wheels         []string
	pkgs           []string
	uvBin          string
	env            []string
	venvTimeout    time.Duration
	installTimeout time.Duration
	emitter        *ProgressEmitter
	quietStdout    bool
}

func cleanManagedVenvPackages(opts ManagedVenvOptions) ([]string, []string, error) {
	wheels, err := cleanVenvSpecs(opts.WheelURLs)
	if err != nil {
		return nil, nil, err
	}
	pkgs, err := cleanVenvSpecs(opts.Packages)
	if err != nil {
		return nil, nil, err
	}
	if len(wheels) == 0 && len(pkgs) == 0 {
		return nil, nil, NewPrepError("invalid_input", 2, map[string]any{"failure_cause": "managed_venv_packages_required"})
	}
	return wheels, pkgs, nil
}

func resolveManagedVenvPlan(opts ManagedVenvOptions) (managedVenvPlan, error) {
	family := strings.TrimSpace(opts.Family)
	if _, ok := managedVenvFamilies[family]; !ok {
		return managedVenvPlan{}, NewPrepError("invalid_input", 2, map[string]any{"failure_cause": "unsupported_family"})
	}
	wheels, pkgs, err := cleanManagedVenvPackages(opts)
	if err != nil {
		return managedVenvPlan{}, err
	}
	if opts.UVTimeout < 0 {
		return managedVenvPlan{}, NewPrepError("invalid_input", 2, nil)
	}
	venvTimeout, installTimeout := defaultUVVenvTimeout, defaultUVInstallTimeout
	if opts.UVTimeout > 0 {
		venvTimeout, installTimeout = opts.UVTimeout, opts.UVTimeout
	}
	uvBin := strings.TrimSpace(opts.UVPath)
	if uvBin == "" {
		uvBin = FindUV()
	}
	if uvBin == "" {
		return managedVenvPlan{}, NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": "uv_not_found"})
	}
	env, err := ApplySubprocessProxyEnv(os.Environ(), strings.TrimSpace(opts.ProxyOrigin), "")
	if err != nil {
		return managedVenvPlan{}, err
	}
	return managedVenvPlan{
		opts: opts, family: family, wheels: wheels, pkgs: pkgs, uvBin: uvBin, env: env,
		venvTimeout: venvTimeout, installTimeout: installTimeout,
		emitter:     resolveEngineEmitter(opts.Emitter, opts.ProgressStream, opts.OnProgress),
		quietStdout: opts.ProgressStream != nil || opts.Emitter != nil,
	}, nil
}

func createManagedVenvDir(ctx context.Context, plan managedVenvPlan, venvDir string) error {
	if strings.ContainsAny(plan.opts.Python, "\x00\r\n") {
		return NewPrepError("invalid_input", 2, nil)
	}
	pyVer := strings.TrimSpace(plan.opts.Python)
	if pyVer == "" {
		pyVer = "3.12"
	}
	if strings.HasPrefix(pyVer, "-") {
		return NewPrepError("invalid_input", 2, nil)
	}
	return runUVCommand(ctx, plan.uvBin, []string{"venv", "--python", pyVer, venvDir}, plan.env, plan.venvTimeout, plan.quietStdout)
}

func installManagedVenvPackages(ctx context.Context, plan managedVenvPlan, venvDir, venvPy string) error {
	pipArgs := []string{"pip", "install"}
	if plan.opts.Upgrade {
		pipArgs = append(pipArgs, "--upgrade")
	}
	pipArgs = append(append(append(pipArgs, "--python", venvPy), plan.wheels...), plan.pkgs...)
	if err := runUVCommand(ctx, plan.uvBin, pipArgs, plan.env, plan.installTimeout, plan.quietStdout); err != nil {
		return err
	}
	if len(findVenvDistInfos(venvDir, plan.family)) == 0 {
		return NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": "engine_package_missing:" + plan.family})
	}
	return nil
}

func ensureManagedVenvInstallation(ctx context.Context, plan managedVenvPlan, target, venvDir, venvPy, instPath string) error {
	if plan.opts.Upgrade && isRegularFileFollow(instPath) {
		return nil
	}
	execRes, err := engines.InitInstallation(ctx, engines.InitInstallationOptions{
		Family: plan.family, Executable: venvPy, OutPath: instPath,
		WorkingDirectory: target, RuntimeRoots: []string{venvDir},
	})
	if err != nil {
		return NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": "io_error"})
	}
	if execRes.ExitCode != 0 {
		cause := "io_error"
		if len(execRes.Limitations) > 0 && execRes.Limitations[0] != "" {
			cause = execRes.Limitations[0]
		}
		return NewPrepError("engine_install_failed", 2, map[string]any{"failure_cause": cause})
	}
	return nil
}

func finalizeManagedVenvInstall(ctx context.Context, plan managedVenvPlan, target string, existingReceipt map[string]any) (map[string]any, error) {
	venvDir := filepath.Join(target, "venv")
	instPath := filepath.Join(target, "installation.json")
	if err := ensureManagedVenvInstallation(ctx, plan, target, venvDir, managedVenvPython(venvDir), instPath); err != nil {
		return nil, err
	}
	fallbackVer := InferManagedVersion(plan.family, plan.opts.Version, "", plan.pkgs, plan.wheels, "")
	resolvedVer := refreshInstallationVersion(target, plan.family, fallbackVer)
	effSource := resolveManagedVenvReceiptSource(plan.family, plan.opts.SourceURL, plan.wheels, existingReceipt, plan.opts.Upgrade)
	installedAt := ""
	if plan.opts.Upgrade {
		installedAt = fallbackReceiptField("", existingReceipt, "installed_at")
	}
	receiptPath, err := WriteManagedEngineReceipt(target, ManagedEngineReceiptOptions{
		Family: plan.family, InstallMode: ManagedVenvInstallMode, Version: resolvedVer,
		ReleaseID: fallbackReceiptField(plan.opts.ReleaseID, existingReceipt, "release_id"),
		BuildID:   fallbackReceiptField(plan.opts.BuildID, existingReceipt, "build_id"),
		SourceURL: effSource, InstalledAt: installedAt,
	})
	if err != nil {
		return nil, err
	}
	if err := SyncDirectory(target); err != nil {
		return nil, diskErr(err)
	}
	var verOut any
	if resolvedVer != "" {
		verOut = resolvedVer
	}
	return map[string]any{
		"out": target, "family": plan.family, "installation_path": instPath,
		"managed_receipt": receiptPath, "install_mode": ManagedVenvInstallMode,
		"version": verOut, "status": "done",
	}, nil
}

// PrepareManagedVenv creates or upgrades a managed Python venv engine with installation.json and receipt.
func PrepareManagedVenv(ctx context.Context, opts ManagedVenvOptions) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	plan, err := resolveManagedVenvPlan(opts)
	if err != nil {
		return nil, err
	}
	plan.emitter.Emit("creating_venv", 0, nil, nil, nil, nil, "", false)
	target, createdRoot, existingReceipt, err := prepareVenvTargetDir(opts, plan.family)
	if err != nil {
		return nil, err
	}
	succeeded := false
	defer func() {
		if !succeeded && createdRoot != "" {
			_ = os.RemoveAll(createdRoot)
		}
	}()

	venvDir := filepath.Join(target, "venv")
	if !opts.Upgrade {
		if err := createManagedVenvDir(ctx, plan, venvDir); err != nil {
			return nil, err
		}
	}
	plan.emitter.Emit("installing_packages", 0, nil, nil, nil, nil, "", false)
	if err := installManagedVenvPackages(ctx, plan, venvDir, managedVenvPython(venvDir)); err != nil {
		return nil, err
	}
	plan.emitter.Emit("registering_engine", 0, nil, nil, nil, nil, "", false)
	result, err := finalizeManagedVenvInstall(ctx, plan, target, existingReceipt)
	if err != nil {
		return nil, err
	}
	succeeded = true
	return result, nil
}

func resolveManagedVenvReceiptSource(family, explicitSource string, wheels []string, existingReceipt map[string]any, upgrade bool) string {
	if s := SanitizeReceiptSourceURL(explicitSource); s != "" {
		return s
	}
	for _, w := range wheels {
		if wheelMatchesManagedFamily(w, family) {
			return SanitizeReceiptSourceURL(w)
		}
	}
	if !upgrade && len(wheels) > 0 {
		return SanitizeReceiptSourceURL(wheels[0])
	}
	if prev := SanitizeReceiptSourceURL(fallbackReceiptField("", existingReceipt, "source_url")); prev != "" {
		return prev
	}
	if len(wheels) > 0 {
		return SanitizeReceiptSourceURL(wheels[0])
	}
	return ""
}

func isRegularFileFollow(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}
