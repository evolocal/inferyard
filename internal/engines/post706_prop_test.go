package engines

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/evidence"
)

func propRandomCase(rt *rapid.T, name, s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch >= 'a' && ch <= 'z' && rapid.Bool().Draw(rt, name+"_up_"+strconv.Itoa(i)) {
			ch -= 'a' - 'A'
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func TestPropRejectAndSanitizeExtendedCredentialArguments(t *testing.T) {
	lowerCredPrefixes := []string{
		"sk-", "hf_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_",
		"ms-", "sb_publishable_", "sb_secret_", "tskey-",
	}
	exactCredPrefixes := []string{"AKIA", "eyJ"}
	sensitiveFlags := []string{
		"--api-key", "--api-key-file", "--password", "--token", "-hft", "--hf-token", "--hf_token",
	}
	safeFlags := []string{"--host", "--port", "--ctx-size", "--threads", "--batch-size"}

	rapid.Check(t, func(rt *rapid.T) {
		nSafe := rapid.IntRange(0, 6).Draw(rt, "nSafe")
		safeArgs := make([]string, 0, nSafe*2)
		for i := range nSafe {
			fl := rapid.SampledFrom(safeFlags).Draw(rt, "safeFlag_"+strconv.Itoa(i))
			val := rapid.StringMatching(`[0-9]{1,5}`).Draw(rt, "safeVal_"+strconv.Itoa(i))
			if rapid.Bool().Draw(rt, "safeInline_"+strconv.Itoa(i)) {
				safeArgs = append(safeArgs, fl+"="+val)
			} else {
				safeArgs = append(safeArgs, fl, val)
			}
		}
		if err := RejectCredentialArguments(safeArgs); err != nil {
			rt.Fatalf("RejectCredentialArguments rejected safe args %v: %v", safeArgs, err)
		}

		var credTok string
		if rapid.Bool().Draw(rt, "useExactPrefix") {
			pfx := rapid.SampledFrom(exactCredPrefixes).Draw(rt, "exactPfx")
			credTok = pfx + rapid.StringMatching(`[A-Za-z0-9_-]{8,16}`).Draw(rt, "exactBody")
		} else {
			pfx := rapid.SampledFrom(lowerCredPrefixes).Draw(rt, "lowerPfx")
			credTok = propRandomCase(rt, "pfxCase", pfx) + rapid.StringMatching(`[A-Za-z0-9_-]{8,16}`).Draw(rt, "lowerBody")
		}

		var credArgs []string
		if rapid.Bool().Draw(rt, "credInline") {
			credArgs = append(slices.Clone(safeArgs), "--custom-opt="+credTok)
		} else {
			credArgs = append(slices.Clone(safeArgs), credTok)
		}
		err := RejectCredentialArguments(credArgs)
		var pf *evidence.PreflightError
		if !errors.As(err, &pf) || pf.Code != "engine_credentials_forbidden" {
			rt.Fatalf("RejectCredentialArguments(%v) = %v, want engine_credentials_forbidden", credArgs, err)
		}

		sensFlagRaw := rapid.SampledFrom(sensitiveFlags).Draw(rt, "sensFlag")
		sensFlag := propRandomCase(rt, "sensCase", sensFlagRaw)
		sensVal := rapid.StringMatching(`[a-zA-Z0-9]{6,12}`).Draw(rt, "sensVal")
		insertAt := rapid.IntRange(0, len(safeArgs)).Draw(rt, "insertAt")
		withSens := make([]string, 0, len(safeArgs)+2)
		withSens = append(withSens, safeArgs[:insertAt]...)
		if rapid.Bool().Draw(rt, "sensInline") {
			withSens = append(withSens, sensFlag+"="+sensVal)
		} else {
			withSens = append(withSens, sensFlag, sensVal)
		}
		withSens = append(withSens, safeArgs[insertAt:]...)
		origCopy := slices.Clone(withSens)

		if err := RejectCredentialArguments(withSens); !errors.As(err, &pf) || pf.Code != "engine_credentials_forbidden" {
			rt.Fatalf("RejectCredentialArguments(%v) = %v, want engine_credentials_forbidden", withSens, err)
		}
		sanitized := SanitizedStartupArguments(withSens)
		if !slices.Equal(withSens, origCopy) {
			rt.Fatalf("SanitizedStartupArguments mutated input slice")
		}
		if !slices.Equal(sanitized, safeArgs) {
			rt.Fatalf("SanitizedStartupArguments(%v) = %v, want %v", withSens, sanitized, safeArgs)
		}
	})
}

func TestPropDetectWorkspaceEngineLayerPriority(t *testing.T) {
	baseTmp := t.TempDir()
	cwd := filepath.Join(baseTmp, "cwd")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if wd, err := os.Getwd(); err == nil {
		t.Cleanup(func() { _ = os.Chdir(wd) })
	}
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", baseTmp)
	t.Setenv("USERPROFILE", baseTmp)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(baseTmp, "xdg"))
	t.Setenv("AppData", filepath.Join(baseTmp, "appdata"))
	t.Setenv("PATH", "")
	t.Setenv("VIRTUAL_ENV", "")
	t.Setenv("CONDA_PREFIX", "")

	binName := "llama-server"
	if runtime.GOOS == "windows" {
		binName = "llama-server.exe"
	}

	seq := 0
	rapid.Check(t, func(rt *rapid.T) {
		seq++
		caseDir := filepath.Join(baseTmp, "case_"+strconv.Itoa(seq))
		home := filepath.Join(caseDir, "home")
		xdg := filepath.Join(caseDir, "xdg")
		appdata := filepath.Join(caseDir, "appdata")
		for _, d := range []string{home, xdg, appdata} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				rt.Fatalf("mkdir %s: %v", d, err)
			}
		}
		_ = os.Setenv("HOME", home)
		_ = os.Setenv("USERPROFILE", home)
		_ = os.Setenv("XDG_CONFIG_HOME", xdg)
		_ = os.Setenv("AppData", appdata)

		subBase := "zzz-" + rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, "subBase")
		subCustom := "mmm-" + rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, "subCustom")
		subDefault := "aaa-" + rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, "subDefault")

		baseBin := writeTestFile(t, filepath.Join(caseDir, subBase, binName), []byte("base"), 0o755)
		baseRes, ok := safeResolve(baseBin)
		if !ok {
			rt.Fatalf("resolve base bin")
		}

		useTilde := rapid.Bool().Draw(rt, "useTilde")
		var customWSPath, settingsWS string
		if useTilde {
			relName := "studio-ws-" + rapid.StringMatching(`[a-z0-9]{2,5}`).Draw(rt, "relName")
			customWSPath = filepath.Join(home, relName)
			settingsWS = "~/" + relName
		} else {
			customWSPath = filepath.Join(caseDir, "custom-ws-"+rapid.StringMatching(`[a-z0-9]{2,5}`).Draw(rt, "absName"))
			settingsWS = customWSPath
		}
		customBin := writeTestFile(t, filepath.Join(customWSPath, "engines", subCustom, binName), []byte("custom"), 0o755)
		customRes, ok := safeResolve(customBin)
		if !ok {
			rt.Fatalf("resolve custom bin")
		}

		cfgDir, err := os.UserConfigDir()
		if err != nil {
			rt.Fatalf("UserConfigDir: %v", err)
		}
		settingsPath := filepath.Join(cfgDir, "InferYard Studio", "settings.json")
		writeTestFile(t, settingsPath, []byte(`{"workspace_root":`+strconv.Quote(settingsWS)+`}`), 0o644)

		defaultParent := filepath.Join(home, ".inferyard")
		if rapid.Bool().Draw(rt, "useWorkspaceSubdir") {
			defaultParent = filepath.Join(home, ".inferyard", "workspace")
		}
		defaultBin := writeTestFile(t, filepath.Join(defaultParent, "engines", subDefault, binName), []byte("default"), 0o755)
		defaultRes, ok := safeResolve(defaultBin)
		if !ok {
			rt.Fatalf("resolve default bin")
		}

		extraPaths := []string{baseBin}
		if rapid.Bool().Draw(rt, "dupBase") {
			extraPaths = append(extraPaths, baseBin)
		}

		execRes, err := Detect(context.Background(), DetectOptions{ExtraPaths: extraPaths})
		if err != nil || execRes == nil || execRes.Result == nil {
			rt.Fatalf("Detect failed: exec=%+v err=%v", execRes, err)
		}

		seen := map[dedupeKey]bool{}
		idxBase, idxCustom, idxDefault := -1, -1, -1
		for i, c := range execRes.Result.Candidates {
			k := dedupeKey{family: c.Family, target: c.Executable}
			if seen[k] {
				rt.Fatalf("duplicate candidate %+v in %v", k, execRes.Result.Candidates)
			}
			seen[k] = true
			if c.Family != "llama-cpp" {
				continue
			}
			switch c.Executable {
			case baseRes:
				idxBase = i
			case customRes:
				idxCustom = i
			case defaultRes:
				idxDefault = i
			}
		}
		if idxBase < 0 || idxCustom < 0 || idxDefault < 0 {
			rt.Fatalf("missing detected llama-cpp candidates: base=%d custom=%d default=%d (all=%v)",
				idxBase, idxCustom, idxDefault, execRes.Result.Candidates)
		}
		if !(idxBase < idxCustom && idxCustom < idxDefault) {
			rt.Fatalf("layer priority violated: idxBase=%d idxCustom=%d idxDefault=%d (want base < custom < default)",
				idxBase, idxCustom, idxDefault)
		}
	})
}

func TestPropValidateNInferFormalPositionalArguments(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		modelName := rapid.StringMatching(`[a-z][a-z0-9_-]{1,10}\.ninfer`).Draw(rt, "modelName")
		otherName := "other_" + modelName
		modelPath := filepath.Join(baseTmp, "m_"+strconv.Itoa(seq), modelName)
		otherPath := filepath.Join(baseTmp, "m_"+strconv.Itoa(seq), otherName)
		ctxSize := rapid.IntRange(512, 131072).Draw(rt, "ctxSize")
		otherCtx := ctxSize + rapid.IntRange(1, 4096).Draw(rt, "ctxDelta")

		args := []string{modelPath}
		if rapid.Bool().Draw(rt, "ctxInline") {
			args = append(args, "--max-context="+strconv.Itoa(ctxSize))
		} else {
			args = append(args, "--max-context", strconv.Itoa(ctxSize))
		}
		nExtra := rapid.IntRange(0, 4).Draw(rt, "nExtra")
		for i := range nExtra {
			k := rapid.SampledFrom([]string{"--model-id", "--kv-dtype", "--spec", "--draft-tokens", "--host", "--port"}).Draw(rt, "ek_"+strconv.Itoa(i))
			v := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "ev_"+strconv.Itoa(i))
			args = append(args, k, v)
		}

		if err := ValidateLocalArguments("ninfer", args, modelPath, ctxSize, ""); err != nil {
			rt.Fatalf("ValidateLocalArguments(ninfer) valid positional args %v failed: %v", args, err)
		}

		var pf *evidence.PreflightError
		if err := ValidateLocalArguments("ninfer", args, otherPath, ctxSize, ""); !errors.As(err, &pf) || pf.Code != "local_engine_model_argument_mismatch" {
			rt.Fatalf("mismatched model err = %v, want local_engine_model_argument_mismatch", err)
		}
		if err := ValidateLocalArguments("ninfer", args, modelPath, otherCtx, ""); !errors.As(err, &pf) || pf.Code != "local_engine_context_argument_mismatch" {
			rt.Fatalf("mismatched context err = %v, want local_engine_context_argument_mismatch", err)
		}

		credTok := rapid.SampledFrom([]string{"--api-key", "sk-1234567890", "--opt=hf_abcdef1234", "https://u:p@127.0.0.1:8080"}).Draw(rt, "credTok")
		credArgs := append(slices.Clone(args), credTok)
		if err := ValidateLocalArguments("ninfer", credArgs, modelPath, ctxSize, ""); !errors.As(err, &pf) || pf.Code != "engine_credentials_forbidden" {
			rt.Fatalf("credential in ninfer positional args err = %v, want engine_credentials_forbidden", err)
		}

		dashFirst := append([]string{"--max-context", strconv.Itoa(ctxSize)}, modelPath)
		if err := ValidateLocalArguments("ninfer", dashFirst, modelPath, ctxSize, ""); err == nil {
			rt.Fatalf("ninfer args starting with '-' must fail positional model extraction: %v", dashFirst)
		}
	})
}
