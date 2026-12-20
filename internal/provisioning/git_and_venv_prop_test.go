package provisioning

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Bug ID: INF-696-provisioning-03
// Property: venv_subprocess_sanitizes_dangerous_git_env_preserves_safe_vars
func TestPropVenvSubprocessSanitizesDangerousGitEnv(t *testing.T) {
	dangerousKeys := []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM",
		"GIT_CONFIG_PARAMETERS", "GIT_ASKPASS", "GIT_SSH_COMMAND", "GIT_EXEC_PATH",
		"SSH_ASKPASS",
	}

	// Sub-property 1: pure env sanitization across all platforms.
	rapid.Check(t, func(rt *rapid.T) {
		var env []string
		wantSafe := map[string]string{}

		for _, k := range dangerousKeys {
			if rapid.Bool().Draw(rt, "drop_"+k) {
				env = append(env, k+"=/evil/"+strings.ToLower(k))
			}
		}
		caVal := "/etc/ssl/certs/ca-" + rapid.StringMatching(`[a-z0-9]{2,8}`).Draw(rt, "ca") + ".pem"
		env = append(env, "GIT_SSL_CAINFO="+caVal)
		wantSafe["GIT_SSL_CAINFO"] = caVal

		safeKey := "SAFE_" + rapid.StringMatching(`[A-Z0-9]{2,8}`).Draw(rt, "safeKey")
		safeVal := rapid.StringMatching(`[a-z0-9_/-]{2,12}`).Draw(rt, "safeVal")
		env = append(env, safeKey+"="+safeVal)
		wantSafe[safeKey] = safeVal

		got := SanitizeInstallGitEnv(env)
		gotMap := map[string]string{}
		for _, entry := range got {
			k, v, ok := strings.Cut(entry, "=")
			if ok {
				gotMap[k] = v
			}
		}
		for _, dk := range dangerousKeys {
			if _, exists := gotMap[dk]; exists {
				rt.Fatalf("dangerous git env %q survived sanitization: %v", dk, got)
			}
		}
		for k, v := range wantSafe {
			if gotMap[k] != v {
				rt.Fatalf("safe env %s=%q was not preserved (got %q)", k, v, gotMap[k])
			}
		}
		if gotMap["GIT_TERMINAL_PROMPT"] != "0" || gotMap["GIT_CONFIG_COUNT"] != "1" ||
			gotMap["GIT_CONFIG_KEY_0"] != "credential.helper" || gotMap["GIT_CONFIG_VALUE_0"] != "" {
			rt.Fatalf("missing non-interactive git overrides in %v", got)
		}
	})

	// Sub-property 2: live psRunVenvSubprocess child env verification on Unix.
	if runtime.GOOS != "windows" {
		tmp := t.TempDir()
		seq := 0
		rapid.Check(t, func(rt *rapid.T) {
			seq++
			if seq > 15 {
				// Subprocess spawns are heavier than pure checks; 15 randomized subsets keep -race fast.
				return
			}
			dumpFile := filepath.Join(tmp, "env_"+strconv.Itoa(seq)+".txt")
			override := map[string]string{
				"GIT_SSL_CAINFO": "/tmp/custom-ca.pem",
				"SAFE_PROBE":     "ok_" + strconv.Itoa(seq),
			}
			for _, dk := range dangerousKeys {
				if rapid.Bool().Draw(rt, "sub_"+dk) {
					override[dk] = "/tmp/hijack_" + dk
				}
			}
			err := psRunVenvSubprocess(
				context.Background(),
				[]string{"/bin/sh", "-c", `env > "$1"`, "sh", dumpFile},
				"",
				override,
				5*time.Second,
				true,
			)
			if err != nil {
				rt.Fatalf("psRunVenvSubprocess failed: %v", err)
			}
			raw, err := os.ReadFile(dumpFile)
			if err != nil {
				rt.Fatalf("read child env dump: %v", err)
			}
			childEnv := map[string]string{}
			for _, line := range strings.Split(string(raw), "\n") {
				if k, v, ok := strings.Cut(line, "="); ok {
					childEnv[k] = v
				}
			}
			for _, dk := range dangerousKeys {
				if v, exists := childEnv[dk]; exists {
					rt.Fatalf("psRunVenvSubprocess leaked dangerous %s=%q to child", dk, v)
				}
			}
			if childEnv["GIT_SSL_CAINFO"] != "/tmp/custom-ca.pem" || childEnv["SAFE_PROBE"] != "ok_"+strconv.Itoa(seq) {
				rt.Fatalf("psRunVenvSubprocess dropped safe env vars: %+v", childEnv)
			}
			if childEnv["GIT_TERMINAL_PROMPT"] != "0" || childEnv["GIT_CONFIG_COUNT"] != "1" ||
				childEnv["GIT_CONFIG_KEY_0"] != "credential.helper" || childEnv["GIT_CONFIG_VALUE_0"] != "" {
				rt.Fatalf("psRunVenvSubprocess missing git non-interactive overrides: %+v", childEnv)
			}
		})
	}
}

// Bug ID: INF-CORE-3394fccd-01
// Property: sanitize_install_git_env_isolation_and_idempotence
func TestPropSanitizeInstallGitEnvIsolationAndIdempotence(t *testing.T) {
	droppedPool := []string{
		"GIT_DIR", "git_dir", "GIT_WORK_TREE", "GIT_EXEC_PATH", "GIT_ASKPASS",
		"GIT_SSH_COMMAND", "GIT_SSH", "GIT_CONFIG", "GIT_CONFIG_GLOBAL",
		"GIT_CONFIG_SYSTEM", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0",
		"git_config_custom", "GIT_TERMINAL_PROMPT", "SSH_ASKPASS", "SSH_ASKPASS_REQUIRE",
		"GIT_PROXY_COMMAND", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	}
	preservedPool := []string{
		"GIT_SSL_CAINFO", "GIT_SSL_NO_VERIFY", "GIT_SSL_CAPATH",
		"HTTPS_PROXY", "NO_PROXY", "PATH", "HOME", "CUSTOM_VAR_1", "CUSTOM_VAR_2",
	}
	wantTail := []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=",
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 20).Draw(rt, "nVars")
		env := make([]string, 0, n)
		var expectedPreserved []string

		for i := 0; i < n; i++ {
			isDrop := rapid.Bool().Draw(rt, "isDrop_"+strconv.Itoa(i))
			val := rapid.StringMatching(`[a-zA-Z0-9._:/-]{0,12}`).Draw(rt, "v_"+strconv.Itoa(i))
			if isDrop {
				k := rapid.SampledFrom(droppedPool).Draw(rt, "dk_"+strconv.Itoa(i))
				if !isDroppedInstallGitEnvKey(k) {
					rt.Fatalf("isDroppedInstallGitEnvKey(%q) = false, want true", k)
				}
				env = append(env, k+"="+val)
			} else {
				k := rapid.SampledFrom(preservedPool).Draw(rt, "pk_"+strconv.Itoa(i))
				if isDroppedInstallGitEnvKey(k) {
					rt.Fatalf("isDroppedInstallGitEnvKey(%q) = true, want false", k)
				}
				entry := k + "=" + val
				env = append(env, entry)
				expectedPreserved = append(expectedPreserved, entry)
			}
		}

		once := SanitizeInstallGitEnv(env)

		// 1 & 2. Exact preserved entries in original relative order followed by exact 4 overrides.
		wantOnce := append(append([]string(nil), expectedPreserved...), wantTail...)
		if !slices.Equal(once, wantOnce) {
			rt.Fatalf("SanitizeInstallGitEnv mismatch:\ngot:  %v\nwant: %v", once, wantOnce)
		}

		// 3. Strict idempotence.
		twice := SanitizeInstallGitEnv(once)
		if !slices.Equal(twice, once) {
			rt.Fatalf("SanitizeInstallGitEnv not idempotent:\nonce:  %v\ntwice: %v", once, twice)
		}
	})
}

// Bug ID: INF-CORE-5cf3addd-01
// Property: managed_venv_companion_dedup_pep503_and_pep508_markers
func TestPropManagedVenvCompanionDedupPEP503AndPEP508Markers(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. normalizePyDistName maps case, '_', '.', '-' variants to identical normalized name.
		part1 := rapid.StringMatching(`[a-z]{2,6}`).Draw(rt, "p1")
		part2 := rapid.StringMatching(`[a-z]{2,6}`).Draw(rt, "p2")
		sep1 := rapid.SampledFrom([]string{"-", "_", "."}).Draw(rt, "sep1")
		sep2 := rapid.SampledFrom([]string{"-", "_", "."}).Draw(rt, "sep2")
		v1 := strings.ToUpper(part1) + sep1 + part2
		v2 := part1 + sep2 + strings.ToUpper(part2)
		if normalizePyDistName(v1) != normalizePyDistName(v2) {
			rt.Fatalf("PEP 503 normalization mismatch: %q->%q vs %q->%q", v1, normalizePyDistName(v1), v2, normalizePyDistName(v2))
		}

		// 2, 3, 4. mergeManagedVenvCompanionPackages for mlx-lm with tiktoken wheels/specs/markers.
		tikCase := rapid.SampledFrom([]string{"tiktoken", "TikToken", "TIKTOKEN"}).Draw(rt, "tikCase")
		tikVer := rapid.SampledFrom([]string{"", ">=0.7.0", "==0.8.0"}).Draw(rt, "tikVer")
		mode := rapid.SampledFrom([]string{
			"absent", "uncond_pkg", "uncond_wheel_url", "uncond_wheel_path", "conditional_marker_only",
		}).Draw(rt, "tikMode")

		wheels := []string{"https://example.invalid/mlx_lm-0.25.0-py3-none-any.whl"}
		pkgs := []string{"numpy>=1.26"}
		switch mode {
		case "uncond_pkg":
			pkgs = append(pkgs, tikCase+tikVer)
		case "uncond_wheel_url":
			wheels = append(wheels, "https://example.invalid/"+tikCase+"-0.8.0-cp312-cp312-macosx_14_0_arm64.whl")
		case "uncond_wheel_path":
			wheels = append(wheels, "/wheels/"+tikCase+"-0.8.0-py3-none-any.whl")
		case "conditional_marker_only":
			pkgs = append(pkgs, tikCase+tikVer+"; python_version < '3.12'")
		}

		origWheels := append([]string(nil), wheels...)
		origPkgs := append([]string(nil), pkgs...)

		merged := mergeManagedVenvCompanionPackages("mlx-lm", wheels, pkgs)

		// Must not mutate input slices.
		if !slices.Equal(wheels, origWheels) || !slices.Equal(pkgs, origPkgs) {
			rt.Fatalf("mergeManagedVenvCompanionPackages mutated input slices")
		}

		// Check whether unconditional "tiktoken" was appended.
		appended := len(merged) == len(pkgs)+1 && merged[len(merged)-1] == "tiktoken"
		wantAppended := mode == "absent" || mode == "conditional_marker_only"
		if appended != wantAppended {
			rt.Fatalf("mode=%s: merged=%v, wantAppended=%v", mode, merged, wantAppended)
		}
		if !wantAppended && !slices.Equal(merged, pkgs) {
			rt.Fatalf("mode=%s: expected unchanged pkgs %v, got %v", mode, pkgs, merged)
		}

		// Idempotence: re-running mergeManagedVenvCompanionPackages produces identical slice.
		merged2 := mergeManagedVenvCompanionPackages("mlx-lm", wheels, merged)
		if !slices.Equal(merged2, merged) {
			rt.Fatalf("mergeManagedVenvCompanionPackages not idempotent: %v vs %v", merged, merged2)
		}

		// 5. ManagedVenvUpgradePackages("mlx-lm", ver) always includes mlx-vlm and tiktoken.
		targetVer := rapid.SampledFrom([]string{"", "0.26.0", "v0.26.1"}).Draw(rt, "targetVer")
		upg := ManagedVenvUpgradePackages("mlx-lm", targetVer)
		hasVLM, hasTik := false, false
		for _, spec := range upg {
			switch managedVenvSpecDistName(spec) {
			case "mlx-vlm":
				hasVLM = true
			case "tiktoken":
				hasTik = true
			}
		}
		if !hasVLM || !hasTik {
			rt.Fatalf("ManagedVenvUpgradePackages(mlx-lm, %q) = %v missing mlx-vlm or tiktoken", targetVer, upg)
		}
	})
}
