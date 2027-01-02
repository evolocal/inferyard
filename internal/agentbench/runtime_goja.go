package agentbench

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

const (
	PerTestTimeout        = 2 * time.Second
	AgentBenchTestCLIFlag = "__agent-bench-test"
)

type GojaSandbox struct {
	wsRoot     string
	wsRootReal string
	vm         *goja.Runtime
	mu         sync.Mutex
	stdout     []string
	stderr     []string
	modCache   map[string]goja.Value
	assertMod  goja.Value
	pathMod    goja.Value
	fsMod      goja.Value
	cryptoMod  goja.Value
}

func NewGojaSandbox(wsRoot string) (*GojaSandbox, error) {
	absRoot, err := filepath.Abs(wsRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace root: %w", err)
	}
	absRoot = filepath.Clean(absRoot)
	realRoot := absRoot
	if eval, err := filepath.EvalSymlinks(absRoot); err == nil {
		realRoot = filepath.Clean(eval)
	}

	vm := goja.New()
	sb := &GojaSandbox{
		wsRoot:     absRoot,
		wsRootReal: realRoot,
		vm:         vm,
		modCache:   make(map[string]goja.Value),
	}

	sb.installConsole()

	if _, err := sb.runWithTimeout(PerTestTimeout, func() (goja.Value, error) {
		return vm.RunScript("<polyfills>", esPolyfillJS+"\n"+esBuiltinAssertJS)
	}); err != nil {
		return nil, fmt.Errorf("init polyfills: %w", err)
	}

	sb.assertMod = vm.Get("__builtinAssert")
	sb.pathMod = sb.buildPathModule()
	sb.fsMod = sb.buildFSModule()
	sb.cryptoMod = sb.buildCryptoModule()

	return sb, nil
}

func (sb *GojaSandbox) runWithTimeout(timeout time.Duration, fn func() (goja.Value, error)) (goja.Value, error) {
	timer := time.AfterFunc(timeout, func() {
		sb.vm.Interrupt("timeout")
	})
	defer func() {
		timer.Stop()
		sb.vm.ClearInterrupt()
	}()

	val, err := fn()
	if err != nil {
		var intr *goja.InterruptedError
		if errors.As(err, &intr) {
			return nil, fmt.Errorf("execution timed out after %s", timeout)
		}
		return nil, err
	}
	return val, nil
}

func (sb *GojaSandbox) installConsole() {
	consoleObj := sb.vm.NewObject()
	formatArgs := func(call goja.FunctionCall) string {
		parts := make([]string, 0, len(call.Arguments))
		for _, arg := range call.Arguments {
			parts = append(parts, arg.String())
		}
		return strings.Join(parts, " ")
	}
	appendOut := func(call goja.FunctionCall) goja.Value {
		sb.mu.Lock()
		sb.stdout = append(sb.stdout, formatArgs(call))
		sb.mu.Unlock()
		return goja.Undefined()
	}
	appendErr := func(call goja.FunctionCall) goja.Value {
		sb.mu.Lock()
		sb.stderr = append(sb.stderr, formatArgs(call))
		sb.mu.Unlock()
		return goja.Undefined()
	}
	_ = consoleObj.Set("log", appendOut)
	_ = consoleObj.Set("info", appendOut)
	_ = consoleObj.Set("warn", appendErr)
	_ = consoleObj.Set("error", appendErr)
	_ = sb.vm.Set("console", consoleObj)
}

func (sb *GojaSandbox) DrainConsole() (stdout []string, stderr []string) {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	stdout = append([]string(nil), sb.stdout...)
	stderr = append([]string(nil), sb.stderr...)
	sb.stdout = nil
	sb.stderr = nil
	return stdout, stderr
}

func (sb *GojaSandbox) resolveWithinWorkspace(candidate string) (string, error) {
	var target string
	if filepath.IsAbs(candidate) {
		target = filepath.Clean(candidate)
	} else {
		target = filepath.Clean(filepath.Join(sb.wsRoot, candidate))
	}

	if !isGojaSubpath(sb.wsRoot, target) && !isGojaSubpath(sb.wsRootReal, target) {
		return "", fmt.Errorf("sandbox access denied: path %q escapes workspace root", candidate)
	}

	if eval, err := filepath.EvalSymlinks(target); err == nil {
		evalClean := filepath.Clean(eval)
		if !isGojaSubpath(sb.wsRootReal, evalClean) {
			return "", fmt.Errorf("sandbox access denied: symlink %q escapes workspace root", candidate)
		}
		return evalClean, nil
	}

	return target, nil
}

func isGojaSubpath(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && !filepath.IsAbs(rel) && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (sb *GojaSandbox) makeRequire(baseDir string) func(goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			panic(sb.vm.NewTypeError("require() expects a module specifier"))
		}
		spec := strings.TrimSpace(call.Arguments[0].String())
		cleanSpec := strings.TrimPrefix(spec, "node:")
		switch cleanSpec {
		case "assert":
			return sb.assertMod
		case "path":
			return sb.pathMod
		case "fs":
			return sb.fsMod
		case "crypto":
			return sb.cryptoMod
		}

		if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") && !filepath.IsAbs(spec) {
			panic(sb.vm.NewGoError(fmt.Errorf("cannot find module %q (only workspace relative paths and built-ins assert/path/fs/crypto are allowed)", spec)))
		}

		resolved, err := sb.resolveModulePath(baseDir, spec)
		if err != nil {
			panic(sb.vm.NewGoError(err))
		}
		if cached, ok := sb.modCache[resolved]; ok {
			return cached
		}

		val, err := sb.loadModuleFile(resolved)
		if err != nil {
			panic(sb.vm.NewGoError(err))
		}
		return val
	}
}

func (sb *GojaSandbox) resolveModulePath(baseDir, spec string) (string, error) {
	var raw string
	if filepath.IsAbs(spec) {
		raw = filepath.Clean(spec)
	} else {
		raw = filepath.Clean(filepath.Join(baseDir, spec))
	}

	candidates := []string{
		raw,
		raw + ".js",
		raw + ".json",
		filepath.Join(raw, "index.js"),
	}

	var firstSandboxErr error
	for _, cand := range candidates {
		safe, err := sb.resolveWithinWorkspace(cand)
		if err != nil {
			if firstSandboxErr == nil {
				firstSandboxErr = err
			}
			continue
		}
		info, statErr := os.Stat(safe)
		if statErr == nil && !info.IsDir() {
			return safe, nil
		}
	}
	if firstSandboxErr != nil {
		return "", firstSandboxErr
	}
	return "", fmt.Errorf("cannot find module %q from %q", spec, baseDir)
}

func (sb *GojaSandbox) loadModuleFile(absPath string) (goja.Value, error) {
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}

	if strings.EqualFold(filepath.Ext(absPath), ".json") {
		jsonObj := sb.vm.Get("JSON").ToObject(sb.vm)
		parseFn, ok := goja.AssertFunction(jsonObj.Get("parse"))
		if !ok {
			return nil, errors.New("JSON.parse unavailable")
		}
		parsed, err := parseFn(jsonObj, sb.vm.ToValue(string(rawBytes)))
		if err != nil {
			return nil, fmt.Errorf("parse JSON %s: %w", absPath, err)
		}
		sb.modCache[absPath] = parsed
		return parsed, nil
	}

	moduleObj := sb.vm.NewObject()
	exportsObj := sb.vm.NewObject()
	_ = moduleObj.Set("exports", exportsObj)
	sb.modCache[absPath] = exportsObj

	dir := filepath.Dir(absPath)
	relName, relErr := filepath.Rel(sb.wsRootReal, absPath)
	if relErr != nil {
		relName = absPath
	}

	wrapped := "(function(exports, require, module, __filename, __dirname) {\n" + string(rawBytes) + "\n})"
	fnVal, err := sb.vm.RunScript(relName, wrapped)
	if err != nil {
		delete(sb.modCache, absPath)
		return nil, err
	}
	fn, ok := goja.AssertFunction(fnVal)
	if !ok {
		delete(sb.modCache, absPath)
		return nil, fmt.Errorf("module wrapper did not compile to function for %s", relName)
	}

	_, err = fn(
		goja.Undefined(),
		exportsObj,
		sb.vm.ToValue(sb.makeRequire(dir)),
		moduleObj,
		sb.vm.ToValue(absPath),
		sb.vm.ToValue(dir),
	)
	if err != nil {
		delete(sb.modCache, absPath)
		return nil, err
	}

	finalExports := moduleObj.Get("exports")
	sb.modCache[absPath] = finalExports
	return finalExports, nil
}

type TestCaseResult struct {
	Suite      string   `json:"suite"`
	Name       string   `json:"name"`
	Passed     bool     `json:"passed"`
	Error      string   `json:"error,omitempty"`
	DurationMs int64    `json:"duration_ms"`
	Stdout     []string `json:"stdout,omitempty"`
	Stderr     []string `json:"stderr,omitempty"`
}

type registeredTest struct {
	name string
	fn   goja.Callable
}

func RunTestFile(wsRoot, relTestPath string) ([]TestCaseResult, error) {
	sb, err := NewGojaSandbox(wsRoot)
	if err != nil {
		return nil, err
	}

	fullPath, err := sb.resolveWithinWorkspace(relTestPath)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}

	var registered []registeredTest
	_ = sb.vm.Set("test", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) < 2 {
			panic(sb.vm.NewTypeError("test(name, fn) requires name and function"))
		}
		name := call.Arguments[0].String()
		fn, ok := goja.AssertFunction(call.Arguments[1])
		if !ok {
			panic(sb.vm.NewTypeError("test(name, fn) second argument must be a function"))
		}
		registered = append(registered, registeredTest{name: name, fn: fn})
		return goja.Undefined()
	})

	dir := filepath.Dir(fullPath)
	wrapped := "(function(exports, require, module, __filename, __dirname) {\n" + string(rawBytes) + "\n})"
	moduleObj := sb.vm.NewObject()
	exportsObj := sb.vm.NewObject()
	_ = moduleObj.Set("exports", exportsObj)

	_, loadErr := sb.runWithTimeout(PerTestTimeout, func() (goja.Value, error) {
		fnVal, err := sb.vm.RunScript(relTestPath, wrapped)
		if err != nil {
			return nil, err
		}
		fn, ok := goja.AssertFunction(fnVal)
		if !ok {
			return nil, errors.New("test file wrapper failed to compile")
		}
		return fn(
			goja.Undefined(),
			exportsObj,
			sb.vm.ToValue(sb.makeRequire(dir)),
			moduleObj,
			sb.vm.ToValue(fullPath),
			sb.vm.ToValue(dir),
		)
	})
	if loadErr != nil {
		stdout, stderr := sb.DrainConsole()
		return []TestCaseResult{{
			Suite:  relTestPath,
			Name:   "<load>",
			Passed: false,
			Error:  formatJSError(loadErr),
			Stdout: stdout,
			Stderr: stderr,
		}}, nil
	}

	sb.DrainConsole()

	results := make([]TestCaseResult, 0, len(registered))
	for _, tc := range registered {
		start := time.Now()
		_, runErr := sb.runWithTimeout(PerTestTimeout, func() (goja.Value, error) {
			return tc.fn(goja.Undefined())
		})
		dur := time.Since(start).Milliseconds()
		stdout, stderr := sb.DrainConsole()

		res := TestCaseResult{
			Suite:      relTestPath,
			Name:       tc.name,
			Passed:     runErr == nil,
			DurationMs: dur,
			Stdout:     stdout,
			Stderr:     stderr,
		}
		if runErr != nil {
			res.Error = formatJSError(runErr)
		}
		results = append(results, res)
	}

	return results, nil
}

func RunScript(wsRoot, scriptName, scriptSource string) (passed bool, message string, durationMs int64) {
	start := time.Now()
	sb, err := NewGojaSandbox(wsRoot)
	if err != nil {
		return false, err.Error(), time.Since(start).Milliseconds()
	}

	wrapped := "(function(exports, require, module, __filename, __dirname) {\n" + scriptSource + "\n})"
	moduleObj := sb.vm.NewObject()
	exportsObj := sb.vm.NewObject()
	_ = moduleObj.Set("exports", exportsObj)

	_, runErr := sb.runWithTimeout(PerTestTimeout, func() (goja.Value, error) {
		fnVal, err := sb.vm.RunScript(scriptName, wrapped)
		if err != nil {
			return nil, err
		}
		fn, ok := goja.AssertFunction(fnVal)
		if !ok {
			return nil, errors.New("script wrapper failed to compile")
		}
		return fn(
			goja.Undefined(),
			exportsObj,
			sb.vm.ToValue(sb.makeRequire(sb.wsRootReal)),
			moduleObj,
			sb.vm.ToValue(filepath.Join(sb.wsRootReal, scriptName)),
			sb.vm.ToValue(sb.wsRootReal),
		)
	})

	dur := time.Since(start).Milliseconds()
	if runErr != nil {
		return false, formatJSError(runErr), dur
	}
	return true, "ok", dur
}

func formatJSError(err error) string {
	if err == nil {
		return ""
	}
	var jsErr *goja.Exception
	if errors.As(err, &jsErr) {
		return strings.TrimSpace(jsErr.String())
	}
	return strings.TrimSpace(err.Error())
}
