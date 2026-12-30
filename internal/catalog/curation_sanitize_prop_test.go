package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"inferyard/internal/modelguard"
	"pgregory.net/rapid"
)

func TestPropCurationCustomModelScopeEndpointResolve(t *testing.T) {
	var (
		mu       sync.Mutex
		wantPath string
		wantSize int64
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		p, sz := wantPath, wantSize
		mu.Unlock()
		if r.Method == http.MethodHead && r.URL.Path == p {
			w.Header().Set("Content-Length", strconv.FormatInt(sz, 10))
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	rapid.Check(t, func(t *rapid.T) {
		owner := rapid.StringMatching(`[A-Za-z][A-Za-z0-9_-]{2,10}`).Draw(t, "owner")
		repo := rapid.StringMatching(`[A-Za-z][A-Za-z0-9_.-]{2,12}`).Draw(t, "repo")
		rev := rapid.StringMatching(`[0-9a-f]{40}`).Draw(t, "rev")
		fname := rapid.StringMatching(`[a-z][a-z0-9_-]{2,10}`).Draw(t, "fname") + ".gguf"
		sz := rapid.Int64Range(1024, 1<<34).Draw(t, "size")
		basePrefix := rapid.SampledFrom([]string{"", "/mirror/ms", "/proxy/v1"}).Draw(t, "basePrefix")

		msEndpoint := srv.URL + basePrefix
		mu.Lock()
		wantPath = basePrefix + "/api/v1/models/" + owner + "/" + repo + "/repo"
		wantSize = sz
		mu.Unlock()

		rawURL := msEndpoint + "/models/" + owner + "/" + repo + "/resolve/" + rev + "/" + fname
		res, err := ResolveModelURL(context.Background(), ModelResolveRequest{
			URL:                rawURL,
			Kind:               "gguf",
			ModelScopeEndpoint: msEndpoint,
			HTTPClient:         srv.Client(),
		})
		if err != nil {
			t.Fatalf("ResolveModelURL(%q, ms=%q) failed: %v", rawURL, msEndpoint, err)
		}
		if asString(res["platform"]) != "modelscope" || asString(res["repository"]) != owner+"/"+repo {
			t.Fatalf("unexpected resolved identity: %+v", res)
		}
		dlURL := asString(res["download_url"])
		if !strings.HasPrefix(dlURL, msEndpoint+"/api/v1/models/") {
			t.Fatalf("download_url %q did not honor custom msEndpoint %q", dlURL, msEndpoint)
		}
		if gotBytes, ok := res["bytes"].(int64); !ok || gotBytes != sz {
			t.Fatalf("bytes = %v, want %d", res["bytes"], sz)
		}
	})
}

func TestPropCurationModelScopeURLAndMirrorEndpoint(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		owner := rapid.StringMatching(`[A-Za-z][A-Za-z0-9_-]{2,10}`).Draw(t, "owner")
		repo := rapid.StringMatching(`[A-Za-z][A-Za-z0-9_.-]{2,12}`).Draw(t, "repo")
		fname := rapid.StringMatching(`[a-z][a-z0-9_-]{2,10}`).Draw(t, "fname") + ".gguf"
		host := rapid.StringMatching(`[a-z]{3,8}`).Draw(t, "host") + ".mirror.example"
		base := rapid.SampledFrom([]string{"", "/ms-mirror", "/a/b"}).Draw(t, "base")
		msOverride := "https://" + host + base

		u := msOverride + "/models/" + owner + "/" + repo + "/resolve/master/" + fname
		parsed, err := parseCurationResolvableURL(u, "auto", "", msOverride)
		if err != nil {
			t.Fatalf("parseCurationResolvableURL(%q) failed: %v", u, err)
		}
		if parsed.Platform != "modelscope" || parsed.Repository != owner+"/"+repo || parsed.Path != fname {
			t.Fatalf("unexpected parsed URL: %+v", parsed)
		}

		if base != "" {
			wrongBase := "https://" + host + "/wrong/models/" + owner + "/" + repo + "/resolve/master/" + fname
			if _, err := parseCurationResolvableURL(wrongBase, "auto", "", msOverride); err == nil {
				t.Fatalf("parseCurationResolvableURL accepted mismatched base path %q for %q", wrongBase, msOverride)
			}
		}

		mirror := BuildModelScopeMirrorURL(map[string]any{
			"platform":   "huggingface",
			"repository": owner + "/" + repo,
			"path":       fname,
			"kind":       "gguf",
		}, msOverride)
		wantPrefix := msOverride + "/models/" + owner + "/" + repo + "/resolve/master/"
		if !strings.HasPrefix(mirror, wantPrefix) {
			t.Fatalf("BuildModelScopeMirrorURL = %q, want prefix %q", mirror, wantPrefix)
		}
	})
}

func TestPropEvidenceCredTokenDetection(t *testing.T) {
	prefixes := []string{
		"sk-", "hf_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_",
		"github_pat_", "ms-", "sb_publishable_", "sb_secret_", "tskey-",
		"AKIA", "eyJ",
	}
	rapid.Check(t, func(t *rapid.T) {
		pfx := rapid.SampledFrom(prefixes).Draw(t, "prefix")
		body := rapid.StringMatching(`[A-Za-z0-9_-]{8,24}`).Draw(t, "body")
		secret := pfx + body
		flagName := "--" + rapid.StringMatching(`[a-z]{3,8}`).Draw(t, "flagName")

		if !evIsCredToken(secret) {
			t.Fatalf("evIsCredToken(%q) = false, want true", secret)
		}
		if !evIsCredToken(flagName + "=" + secret) {
			t.Fatalf("evIsCredToken(%q) = false, want true", flagName+"="+secret)
		}

		cmd := sanitizeEvidenceCommand([]string{"/usr/bin/llama-server", "--flash-attn", secret, flagName + "=" + secret, "-ngl", "99"})
		for _, tok := range cmd {
			if strings.Contains(tok, body) {
				t.Fatalf("sanitizeEvidenceCommand leaked credential token %q in %v", secret, cmd)
			}
		}

		args := sanitizeEvidenceStartupArgs([]string{"--flash-attn", secret, flagName + "=" + secret})
		for _, tok := range args {
			if strings.Contains(tok, body) {
				t.Fatalf("sanitizeEvidenceStartupArgs leaked credential token %q in %v", secret, args)
			}
		}

		envOut := sanitizeEvidenceEnvStrings(map[string]string{
			"LLAMA_THREADS": "8",
			"CUSTOM_OPT":    secret,
		})
		if _, leaked := envOut["CUSTOM_OPT"]; leaked {
			t.Fatalf("sanitizeEvidenceEnvStrings leaked credential value %q", secret)
		}

		if _, ok := sanitizeEvidenceReqScalar(secret); ok {
			t.Fatalf("sanitizeEvidenceReqScalar accepted credential %q", secret)
		}

		benign := rapid.SampledFrom([]string{"--flash-attn", "8192", "q4_k_m", "--cache-type-k=q8_0", "true"}).Draw(t, "benign")
		if evIsCredToken(benign) {
			t.Fatalf("evIsCredToken falsely flagged benign token %q", benign)
		}
	})
}

func TestPropEvidenceMemoryOverridePreservation(t *testing.T) {
	tb := t
	rapid.Check(t, func(t *rapid.T) {
		explicitOverride := rapid.Bool().Draw(t, "explicitOverride")
		manifestOverride := rapid.Bool().Draw(t, "manifestOverride")
		hasCtx := rapid.Bool().Draw(t, "hasCtx")

		var ctxPtr *int64
		if hasCtx {
			c := rapid.SampledFrom([]int64{4096, 8192, 16384, 32768}).Draw(t, "ctx")
			ctxPtr = &c
		}

		onlyTrue := sanitizeEvidenceLaunchConfig(&EvidenceLaunchConfig{MemoryOverride: true})
		if onlyTrue == nil || !onlyTrue.MemoryOverride {
			t.Fatalf("sanitizeEvidenceLaunchConfig dropped MemoryOverride-only config: %+v", onlyTrue)
		}
		if onlyFalse := sanitizeEvidenceLaunchConfig(&EvidenceLaunchConfig{MemoryOverride: false}); onlyFalse != nil {
			t.Fatalf("sanitizeEvidenceLaunchConfig kept empty MemoryOverride=false config: %+v", onlyFalse)
		}

		rawNonBool := sanitizeRawEvidenceLaunchConfig(map[string]any{
			"context_size":    int64(8192),
			"memory_override": rapid.SampledFrom([]any{"true", 1, "1", nil}).Draw(t, "nonBool"),
		})
		if rawNonBool == nil || rawNonBool.MemoryOverride {
			t.Fatalf("sanitizeRawEvidenceLaunchConfig coerced non-bool memory_override to true: %+v", rawNonBool)
		}

		runDir := tb.TempDir()
		rawManifest, _ := json.Marshal(map[string]any{
			"schema_version":  3,
			"sealed":          true,
			"memory_override": manifestOverride,
		})
		if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), rawManifest, 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}

		lc := extractEvidenceLaunchConfigWithOverride("llama-cpp", nil, nil, ctxPtr, explicitOverride, runDir)
		wantOverride := explicitOverride || manifestOverride
		if wantOverride {
			if lc == nil || !lc.MemoryOverride {
				t.Fatalf("expected MemoryOverride=true (explicit=%v manifest=%v), got %+v", explicitOverride, manifestOverride, lc)
			}
		} else if lc != nil && lc.MemoryOverride {
			t.Fatalf("unexpected MemoryOverride=true when both explicit and manifest are false: %+v", lc)
		}
	})
}

func TestPropCatalogSecurityOverrideRejection(t *testing.T) {
	tb := t
	rapid.Check(t, func(t *rapid.T) {
		placement := rapid.IntRange(0, 6).Draw(t, "placement")
		baseDir := tb.TempDir()
		runDir := filepath.Join(baseDir, "run-sec")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatalf("mkdir runDir: %v", err)
		}

		reportDoc := map[string]any{
			"runs": []any{
				map[string]any{"source": map[string]any{"path": runDir}},
			},
		}
		switch placement {
		case 0:
			reportDoc["security_override"] = true
		case 1:
			reportDoc["model"] = map[string]any{"security_override": true}
		case 2:
			reportDoc["config"] = map[string]any{"model": map[string]any{"security_override": true}}
		case 3:
			reportDoc["trials"] = []any{map[string]any{"security_override": true}}
		case 4:
			reportDoc["runs"] = []any{map[string]any{"security_override": true}}
		case 5:
			fname := rapid.SampledFrom([]string{"manifest.json", "preparation.json", "candidate.json", "inputs.json"}).Draw(t, "companionFile")
			raw, _ := json.Marshal(map[string]any{"security_override": true})
			_ = os.WriteFile(filepath.Join(runDir, fname), raw, 0o600)
		case 6:
			fname := rapid.SampledFrom([]string{"preparation.json", "candidate.json"}).Draw(t, "baseCompanion")
			raw, _ := json.Marshal(map[string]any{"security_override": true})
			_ = os.WriteFile(filepath.Join(baseDir, fname), raw, 0o600)
		}

		err := rejectImportSecurityOverride(reportDoc, baseDir)
		if err == nil || !strings.Contains(err.Error(), "security_override_not_allowed") {
			t.Fatalf("placement=%d expected security_override_not_allowed, got %v", placement, err)
		}

		cleanDir := tb.TempDir()
		cleanDoc := map[string]any{
			"security_override": false,
			"runs":              []any{map[string]any{"source": map[string]any{"path": cleanDir}}},
		}
		if err := rejectImportSecurityOverride(cleanDoc, cleanDir); err != nil {
			t.Fatalf("clean report rejected: %v", err)
		}

		owner := rapid.StringMatching(`[A-Za-z][A-Za-z0-9]{2,8}`).Draw(t, "advOwner")
		repo := owner + "/" + rapid.StringMatching(`[A-Za-z][A-Za-z0-9-]{2,10}`).Draw(t, "advRepo")
		advID := "EVO-SEC-PROP-" + rapid.StringMatching(`[0-9]{4}`).Draw(t, "advNum")
		rawCat := map[string]any{
			"models": []any{
				map[string]any{
					"publisher": owner,
					"artifacts": []any{
						map[string]any{
							"id": "art-sec",
							"sources": map[string]any{
								"hf": map[string]any{"repo": repo},
							},
						},
					},
				},
			},
		}
		activePol := modelguard.Policy{
			SchemaVersion: modelguard.PolicySchemaVersion,
			Definition:    modelguard.PolicyDefinition,
			Advisories: []modelguard.Advisory{{
				ID: advID, Status: "active", Severity: modelguard.VerdictBlock,
				Scope: "repo", Platform: "huggingface", Repo: repo, Summary: "blocked", AddedAt: "2026-12-26",
			}},
		}
		if errs := validateCatalogAgainstSecurityPolicy(rawCat, activePol); len(errs) == 0 || !strings.Contains(errs[0], advID) {
			t.Fatalf("active block advisory missed in catalog validation: %v", errs)
		}
		revokedPol := activePol
		revokedPol.Advisories = []modelguard.Advisory{activePol.Advisories[0]}
		revokedPol.Advisories[0].Status = "revoked"
		if errs := validateCatalogAgainstSecurityPolicy(rawCat, revokedPol); len(errs) != 0 {
			t.Fatalf("revoked advisory falsely blocked catalog: %v", errs)
		}
	})
}

func TestPropStudioImportHardwareLabelFromMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		modelTitle := "ModelTitle-" + rapid.StringMatching(`[A-Z][a-z0-9]{3,8}`).Draw(t, "title")
		cpuName := "CPU-" + rapid.StringMatching(`[A-Za-z0-9 ]{4,12}`).Draw(t, "cpu")
		gpuName := "GPU-" + rapid.StringMatching(`[A-Za-z0-9 ]{4,12}`).Draw(t, "gpu")
		memGB := rapid.Int64Range(8, 512).Draw(t, "memGB")
		hasCPU := rapid.Bool().Draw(t, "hasCPU")
		hasGPU := rapid.Bool().Draw(t, "hasGPU")
		total := rapid.IntRange(10, 120).Draw(t, "total")
		passed := rapid.IntRange(0, total).Draw(t, "passed")
		tps := rapid.Float64Range(5, 200).Draw(t, "tps")

		machine := map[string]any{
			"memory_total_bytes": memGB * GiB,
		}
		if hasCPU {
			machine["cpu"] = cpuName
		}
		if hasGPU {
			machine["gpu"] = gpuName
		}
		run := map[string]any{
			"model": "art-hw-label",
			"profile": map[string]any{
				"title":   modelTitle,
				"engine":  map[string]any{"family": "llama-cpp", "backend": "metal"},
				"machine": machine,
			},
			"facets": map[string]any{
				"bundle_label":   "zh-core · 3.0",
				"bundle_version": "3.0.0",
				"scorer_version": "phase2.v3",
			},
			"source": map[string]any{"run_id": "studio-prop-1"},
			"dashboard": map[string]any{
				"quality":                map[string]any{"numerator": passed, "denominator": total, "complete": true},
				"throughput":             map[string]any{"decode_tokens_per_second": tps},
				"sampled_peak_rss_bytes": int64(4) * GiB,
			},
		}

		rec, rej := extractStudioRun(run, "", "art-hw-label", nil)
		if rej != nil || rec == nil {
			t.Fatalf("extractStudioRun rejected valid run: rec=%+v rej=%+v", rec, rej)
		}
		got := asString(rec.entry["hardware_label"])
		wantBase := strings.TrimSpace(modelTitle)
		if hasCPU {
			wantBase = strings.TrimSpace(cpuName)
		} else if hasGPU {
			wantBase = strings.TrimSpace(gpuName)
		}
		want := fmt.Sprintf("%s %dGB", wantBase, memGB)
		if got != want {
			t.Fatalf("HardwareLabel = %q, want %q (hasCPU=%v hasGPU=%v)", got, want, hasCPU, hasGPU)
		}
	})
}

func TestPropEvidenceStripDanglingLocalPathFlags(t *testing.T) {
	dropFlags := []string{
		"--serve-record", "-md", "--model-draft", "--draft-model",
		"--ple", "--ple-gguf", "--chat-template", "--chat-template-file",
	}
	rapid.Check(t, func(t *rapid.T) {
		flag := rapid.SampledFrom(dropFlags).Draw(t, "dropFlag")
		useEq := rapid.Bool().Draw(t, "useEq")
		secretVal := "localval_" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(t, "val")
		pathVal := "/tmp/" + secretVal + ".gguf"

		argv := []string{"/opt/bin/llama-server", "--flash-attn"}
		if useEq {
			argv = append(argv, flag+"="+pathVal)
		} else {
			argv = append(argv, flag, pathVal)
		}
		argv = append(argv, "-ngl", "99", "--api-key", "supersecret")

		cmdOut := sanitizeEvidenceCommand(argv)
		argsOut := sanitizeEvidenceStartupArgs(argv[1:])

		for _, out := range [][]string{cmdOut, argsOut} {
			for _, tok := range out {
				key, _, _ := strings.Cut(tok, "=")
				if strings.EqualFold(key, flag) || strings.Contains(tok, secretVal) || strings.Contains(tok, "supersecret") {
					t.Fatalf("dangling flag %q or value leaked into %v", flag, out)
				}
			}
			if !slices.Contains(out, "--flash-attn") {
				t.Fatalf("benign --flash-attn stripped from %v", out)
			}
		}
	})
}
