package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeFakeUVScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fake uv script runs on Unix")
	}
	p := filepath.Join(t.TempDir(), "uv")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestManagedVenvFreshInstallAndUpgrade(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "uv.log")
	uvPath := writeFakeUVScript(t, `
echo "$*" >> "`+logFile+`"
if [ "$1" = "venv" ]; then
  venv_dir="$4"
  mkdir -p "$venv_dir/bin" "$venv_dir/lib/python3.12/site-packages"
  printf '#!/bin/sh\nexit 0\n' > "$venv_dir/bin/python3"
  chmod +x "$venv_dir/bin/python3"
  printf 'version = 3.12.7\n' > "$venv_dir/pyvenv.cfg"
  exit 0
fi
if [ "$1" = "pip" ] && [ "$2" = "install" ]; then
  upgrade=0
  py=""
  for arg in "$@"; do
    if [ "$arg" = "--upgrade" ]; then upgrade=1; fi
  done
  while [ $# -gt 0 ]; do
    if [ "$1" = "--python" ]; then py="$2"; shift 2; continue; fi
    shift
  done
  venv_dir="$(dirname "$(dirname "$py")")"
  site="$venv_dir/lib/python3.12/site-packages"
  rm -rf "$site"/vllm-*.dist-info
  if [ "$upgrade" = "1" ]; then
    mkdir -p "$site/vllm-0.32.0.dist-info"
    printf 'Metadata-Version: 2.1\nName: vllm\nVersion: 0.32.0\n' > "$site/vllm-0.32.0.dist-info/METADATA"
  else
    mkdir -p "$site/vllm-0.31.0+cpu.dist-info"
    printf 'Metadata-Version: 2.1\nName: vllm\nVersion: 0.31.0+cpu\n' > "$site/vllm-0.31.0+cpu.dist-info/METADATA"
  fi
  exit 0
fi
exit 1`)

	dest := filepath.Join(t.TempDir(), "engines", "vllm-0.31.0")
	rawWheel := "https://user:secret@example.invalid/wheels/vllm_metal-0.31.0-cp312-macosx_arm64.whl?token=topsecret#frag"
	var progBuf bytes.Buffer

	res, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: dest, Family: "vllm",
		Packages: []string{"vllm==0.31.0"}, WheelURLs: []string{rawWheel},
		Python: "3.12", ReleaseID: "vllm-0.31.0", BuildID: "engine-vllm-macos-arm64",
		UVPath: uvPath, ProgressStream: &progBuf,
	})
	if err != nil {
		t.Fatalf("PrepareManagedVenv fresh failed: %v", err)
	}
	if res["version"] != "0.31.0+cpu" || res["status"] != "done" || res["install_mode"] != ManagedVenvInstallMode {
		t.Fatalf("unexpected fresh result: %v", res)
	}
	for _, stage := range []string{"creating_venv", "installing_packages", "registering_engine"} {
		if !strings.Contains(progBuf.String(), `"stage":"`+stage+`"`) {
			t.Fatalf("missing progress stage %s in %s", stage, progBuf.String())
		}
	}

	outDir := res["out"].(string)
	rcpt := ReadManagedEngineReceipt(outDir)
	if rcpt == nil {
		t.Fatalf("expected readable managed receipt")
	}
	if rcpt["definition"] != ManagedEngineDefinition || rcpt["family"] != "vllm" ||
		rcpt["install_mode"] != ManagedVenvInstallMode || rcpt["version"] != "0.31.0+cpu" ||
		rcpt["release_id"] != "vllm-0.31.0" || rcpt["build_id"] != "engine-vllm-macos-arm64" {
		t.Fatalf("unexpected fresh receipt: %v", rcpt)
	}
	wantSanitized := "https://example.invalid/wheels/vllm_metal-0.31.0-cp312-macosx_arm64.whl"
	if rcpt["source_url"] != wantSanitized {
		t.Fatalf("source_url=%q want=%q", rcpt["source_url"], wantSanitized)
	}
	rawRcpt, _ := os.ReadFile(filepath.Join(outDir, ManagedEngineReceiptName))
	if strings.Contains(string(rawRcpt), "secret") || strings.Contains(string(rawRcpt), "topsecret") {
		t.Fatalf("secret leaked into receipt: %s", string(rawRcpt))
	}
	if st, err := os.Stat(filepath.Join(outDir, ManagedEngineReceiptName)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 receipt mode, got %v %v", st, err)
	}
	origInstalledAt := rcpt["installed_at"].(string)
	if !strings.HasSuffix(origInstalledAt, "Z") {
		t.Fatalf("installed_at must end with Z: %q", origInstalledAt)
	}
	var inst map[string]any
	instRaw, err := os.ReadFile(filepath.Join(outDir, "installation.json"))
	if err != nil || json.Unmarshal(instRaw, &inst) != nil || inst["version"] != "0.31.0+cpu" {
		t.Fatalf("unexpected installation.json: %s err=%v", string(instRaw), err)
	}

	// Upgrade in place: skips uv venv, passes --upgrade, preserves release_id/build_id/installed_at/source_url.
	resUp, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: outDir, Family: "vllm", Packages: []string{"vllm"},
		Upgrade: true, UVPath: uvPath,
	})
	if err != nil {
		t.Fatalf("PrepareManagedVenv upgrade failed: %v", err)
	}
	if resUp["version"] != "0.32.0" {
		t.Fatalf("upgrade version=%v want=0.32.0", resUp["version"])
	}
	rcptUp := ReadManagedEngineReceipt(outDir)
	if rcptUp["version"] != "0.32.0" || rcptUp["release_id"] != "vllm-0.31.0" ||
		rcptUp["build_id"] != "engine-vllm-macos-arm64" || rcptUp["installed_at"] != origInstalledAt ||
		rcptUp["source_url"] != wantSanitized {
		t.Fatalf("unexpected upgraded receipt: %v", rcptUp)
	}
	logBytes, _ := os.ReadFile(logFile)
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "venv ") || !strings.Contains(lines[2], "--upgrade") {
		t.Fatalf("unexpected uv invocations: %v", lines)
	}
}

func TestManagedVenvSpecValidationAndErrors(t *testing.T) {
	uvPath := writeFakeUVScript(t, "exit 0")
	tmp := t.TempDir()

	cases := []struct {
		name   string
		opts   ManagedVenvOptions
		reason string
		cause  string
	}{
		{"bad-family", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f1"), Family: "llama-cpp", Packages: []string{"x"}, UVPath: uvPath}, "invalid_input", "unsupported_family"},
		{"no-pkgs", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f2"), Family: "mlx-lm", UVPath: uvPath}, "invalid_input", "managed_venv_packages_required"},
		{"dash-pkg", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f3"), Family: "mlx-lm", Packages: []string{"--extra-index-url=http://evil"}, UVPath: uvPath}, "invalid_input", ""},
		{"nul-pkg", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f4"), Family: "mlx-lm", Packages: []string{"mlx\x00lm"}, UVPath: uvPath}, "invalid_input", ""},
		{"nl-wheel", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f5"), Family: "mlx-lm", WheelURLs: []string{"a.whl\n--evil"}, UVPath: uvPath}, "invalid_input", ""},
		{"cr-pkg", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f6"), Family: "mlx-lm", Packages: []string{"mlx-lm\rbad"}, UVPath: uvPath}, "invalid_input", ""},
		{"dash-python", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f7"), Family: "mlx-lm", Packages: []string{"mlx-lm"}, Python: "-c", UVPath: uvPath}, "invalid_input", ""},
		{"nl-python", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f8"), Family: "mlx-lm", Packages: []string{"mlx-lm"}, Python: "3.12\n", UVPath: uvPath}, "invalid_input", ""},
		{"neg-timeout", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f9"), Family: "mlx-lm", Packages: []string{"mlx-lm"}, UVTimeout: -time.Second, UVPath: uvPath}, "invalid_input", ""},
		{"bad-proxy", ManagedVenvOptions{OutDir: filepath.Join(tmp, "f10"), Family: "mlx-lm", Packages: []string{"mlx-lm"}, ProxyOrigin: "socks5://127.0.0.1:1080", UVPath: uvPath}, "invalid_proxy_origin", "invalid_proxy_origin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := PrepareManagedVenv(context.Background(), tc.opts)
			prep := assertPrepReason(t, err, tc.reason)
			if tc.cause != "" && prep.Details["failure_cause"] != tc.cause {
				t.Fatalf("cause=%v want=%q", prep.Details["failure_cause"], tc.cause)
			}
			if _, statErr := os.Lstat(tc.opts.OutDir); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("out dir should not remain on failure: %s", tc.opts.OutDir)
			}
		})
	}

	// Missing uv -> uv_not_found.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INFERYARD_UV_DIR", "")
	t.Setenv("INFERYARD_TOOLS_DIR", "")
	t.Setenv("MISE_DATA_DIR", "")
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("HOME", t.TempDir())
	_, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: filepath.Join(tmp, "no-uv"), Family: "mlx-lm", Packages: []string{"mlx-lm"},
	})
	prep := assertPrepReason(t, err, "engine_install_failed")
	if prep.Details["failure_cause"] != "uv_not_found" {
		t.Fatalf("expected uv_not_found, got %v", prep.Details)
	}

	// Symlinked upgrade target rejected before invoking uv.
	realDir := filepath.Join(tmp, "real-mlx")
	pyPath := filepath.Join(realDir, "venv", "bin", "python3")
	_ = os.MkdirAll(filepath.Dir(pyPath), 0o755)
	_ = os.WriteFile(pyPath, []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(filepath.Join(realDir, "installation.json"), []byte(`{"family":"mlx-lm","executable":"`+pyPath+`"}`), 0o600)
	linkDir := filepath.Join(tmp, "link-mlx")
	_ = os.Symlink(realDir, linkDir)
	_, err = PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: linkDir, Family: "mlx-lm", Packages: []string{"mlx-lm"}, Upgrade: true, UVPath: uvPath,
	})
	assertPrepReason(t, err, "invalid_input")
}

func TestManagedVenvFailureCleanupVsUpgradePreserve(t *testing.T) {
	tmp := t.TempDir()

	// 1) Fresh install failure on pip install cleans up createdRoot.
	failPipUV := writeFakeUVScript(t, `
if [ "$1" = "venv" ]; then
  mkdir -p "$4/bin"
  printf '#!/bin/sh\n' > "$4/bin/python3"
  chmod +x "$4/bin/python3"
  exit 0
fi
echo "error: No matching distribution found for https://user:pw@host/pkg" >&2
exit 1`)
	freshFailDir := filepath.Join(tmp, "fresh-fail")
	_, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: freshFailDir, Family: "mlx-lm", Packages: []string{"mlx-lm==99.0.0"}, UVPath: failPipUV,
	})
	prep := assertPrepReason(t, err, "engine_install_failed")
	cause, _ := prep.Details["failure_cause"].(string)
	if !strings.Contains(cause, "No matching distribution") || strings.Contains(cause, "user:pw") {
		t.Fatalf("expected redacted stderr cause, got %q", cause)
	}
	if _, statErr := os.Lstat(freshFailDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("fresh install failure must remove created dir %s", freshFailDir)
	}

	// 2) Timeout -> uv_timeout + cleans up createdRoot.
	slowUV := writeFakeUVScript(t, "sleep 5")
	timeoutDir := filepath.Join(tmp, "timeout-fail")
	_, err = PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: timeoutDir, Family: "mlx-lm", Packages: []string{"mlx-lm"},
		UVPath: slowUV, UVTimeout: 100 * time.Millisecond,
	})
	prep = assertPrepReason(t, err, "engine_install_failed")
	if prep.Details["failure_cause"] != "uv_timeout" {
		t.Fatalf("expected uv_timeout, got %v", prep.Details)
	}
	if _, statErr := os.Lstat(timeoutDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("timeout failure must remove created dir %s", timeoutDir)
	}

	// 3) Missing engine package dist-info -> engine_package_missing:<family> + cleans up.
	depOnlyUV := writeFakeUVScript(t, `
if [ "$1" = "venv" ]; then
  mkdir -p "$4/bin" "$4/lib/python3.12/site-packages/mlx-0.25.0.dist-info"
  printf '#!/bin/sh\n' > "$4/bin/python3"
  chmod +x "$4/bin/python3"
  exit 0
fi
exit 0`)
	depOnlyDir := filepath.Join(tmp, "dep-only")
	_, err = PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: depOnlyDir, Family: "mlx-lm", Packages: []string{"mlx==0.25.0"}, UVPath: depOnlyUV,
	})
	prep = assertPrepReason(t, err, "engine_install_failed")
	if prep.Details["failure_cause"] != "engine_package_missing:mlx-lm" {
		t.Fatalf("expected engine_package_missing:mlx-lm, got %v", prep.Details)
	}
	if _, statErr := os.Lstat(depOnlyDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("missing pkg failure must remove created dir %s", depOnlyDir)
	}

	// 4) Upgrade failure MUST preserve existing managed venv directory intact!
	existingDir := filepath.Join(tmp, "existing-mlx")
	pyPath := filepath.Join(existingDir, "venv", "bin", "python3")
	_ = os.MkdirAll(filepath.Dir(pyPath), 0o755)
	_ = os.WriteFile(pyPath, []byte("#!/bin/sh\n"), 0o755)
	sentinelPath := filepath.Join(existingDir, "keep-me.txt")
	_ = os.WriteFile(sentinelPath, []byte("precious"), 0o600)
	_ = os.WriteFile(filepath.Join(existingDir, "installation.json"), []byte(`{"family":"mlx-lm","executable":"`+pyPath+`"}`), 0o600)

	_, err = PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: existingDir, Family: "mlx-lm", Packages: []string{"mlx-lm"}, Upgrade: true, UVPath: failPipUV,
	})
	assertPrepReason(t, err, "engine_install_failed")
	if got, rErr := os.ReadFile(sentinelPath); rErr != nil || string(got) != "precious" {
		t.Fatalf("upgrade failure must preserve existing dir: %q err=%v", string(got), rErr)
	}
}

func TestManagedVenvProxyEnvAndURLSanitization(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "env.txt")
	uvPath := writeFakeUVScript(t, `
env | sort > "`+envFile+`"
if [ "$1" = "venv" ]; then
  mkdir -p "$4/bin" "$4/lib/python3.12/site-packages/omlx-1.2.3.dist-info"
  printf '#!/bin/sh\n' > "$4/bin/python3"
  chmod +x "$4/bin/python3"
  printf 'Name: omlx\nVersion: 1.2.3\n' > "$4/lib/python3.12/site-packages/omlx-1.2.3.dist-info/METADATA"
  exit 0
fi
exit 0`)

	t.Setenv("INFERYARD_NO_SYSTEM_PROXY", "1")
	t.Setenv("HTTP_PROXY", "http://stale-proxy.invalid:8080")
	t.Setenv("HTTPS_PROXY", "http://stale-proxy.invalid:8080")

	out1 := filepath.Join(t.TempDir(), "omlx-noproxy")
	if _, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: out1, Family: "omlx", Packages: []string{"omlx==1.2.3"}, UVPath: uvPath,
	}); err != nil {
		t.Fatalf("PrepareManagedVenv failed: %v", err)
	}
	env1, _ := os.ReadFile(envFile)
	if strings.Contains(string(env1), "stale-proxy.invalid") {
		t.Fatalf("inherited stale proxy leaked into uv subprocess: %s", string(env1))
	}

	out2 := filepath.Join(t.TempDir(), "omlx-withproxy")
	if _, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: out2, Family: "omlx", Packages: []string{"omlx==1.2.3"},
		ProxyOrigin: "http://127.0.0.1:7890", UVPath: uvPath,
	}); err != nil {
		t.Fatalf("PrepareManagedVenv with proxy failed: %v", err)
	}
	env2, _ := os.ReadFile(envFile)
	if !strings.Contains(string(env2), "HTTPS_PROXY=http://127.0.0.1:7890") {
		t.Fatalf("expected explicit proxy in uv env, got: %s", string(env2))
	}

	if got := SanitizeReceiptSourceURL("https://u:p@Host.Example:8443/path/a.whl?tok=1#f"); got != "https://host.example:8443/path/a.whl" {
		t.Fatalf("SanitizeReceiptSourceURL=%q", got)
	}
	if got := InferManagedVersion("mlx-lm", "", "", []string{"mlx-lm[extra]==0.24.1"}, nil, ""); got != "0.24.1" {
		t.Fatalf("InferManagedVersion pkg=%q", got)
	}
}

func TestFindUVMiseShimsFallbackAndBrokenShimSkip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake uv script runs on Unix")
	}
	home := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INFERYARD_UV_DIR", "")
	t.Setenv("INFERYARD_TOOLS_DIR", "")
	t.Setenv("MISE_DATA_DIR", "")
	t.Setenv("HOME", home)

	shimsDir := filepath.Join(home, ".local", "share", "mise", "shims")
	if err := os.MkdirAll(shimsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shimPath := filepath.Join(shimsDir, "uv")
	if err := os.WriteFile(shimPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := FindUV(); got != "" {
		t.Fatalf("FindUV() with broken mise shim = %q, want empty", got)
	}
	if err := os.WriteFile(shimPath, []byte("#!/bin/sh\necho 'uv 0.13.6'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := FindUV(); got != shimPath {
		t.Fatalf("FindUV() with working mise shim = %q, want %q", got, shimPath)
	}
}
