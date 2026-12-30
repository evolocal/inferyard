package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/modelguard"
)

func TestCatalogBundleEmbedsAndActivatesSecurityPolicy(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	t.Cleanup(modelguard.ClearRuntimePolicy)

	tmp := t.TempDir()
	modelsDir := copyRepoCatalogToTemp(t, repoModelsDir, tmp)
	policy := modelguard.Policy{
		SchemaVersion: modelguard.PolicySchemaVersion,
		Definition:    modelguard.PolicyDefinition,
		Advisories: []modelguard.Advisory{
			{
				ID:       "EVO-SEC-TEST-1001",
				Status:   "active",
				Severity: modelguard.VerdictBlock,
				Scope:    "repo",
				Platform: "huggingface",
				Repo:     "EvilOrg/Poisoned-Test-Model",
				Vector:   "chat_template_injection",
				Summary:  "Synthetic test advisory embedded in catalog bundle.",
				AddedAt:  "2026-12-26",
			},
		},
	}
	writeTestJSON(t, filepath.Join(modelsDir, "security-policy.json"), policy)

	outPath := filepath.Join(tmp, "catalog.bundle.json")
	built, err := BuildCatalogBundle(modelsDir, BuildBundleOptions{OutPath: outPath})
	if err != nil {
		t.Fatalf("BuildCatalogBundle: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(built.Raw, &decoded); err != nil {
		t.Fatalf("decode bundle JSON: %v", err)
	}
	if decoded["security"] == nil {
		t.Fatal("expected catalog bundle to embed security policy section")
	}

	modelguard.ClearRuntimePolicy()
	if _, _, err := LoadBundleFile(outPath); err != nil {
		t.Fatalf("LoadBundleFile: %v", err)
	}
	findings := modelguard.MatchAdvisory(modelguard.SourceIdentity{
		Platform: "huggingface",
		Repo:     "EvilOrg/Poisoned-Test-Model",
	}, modelguard.ActivePolicy())
	if len(findings) == 0 || findings[0].AdvisoryID != "EVO-SEC-TEST-1001" {
		t.Fatalf("expected runtime policy from bundle to match EVO-SEC-TEST-1001, got %+v", findings)
	}
}

func TestVerifyModelsDirCatchesBlockedActiveCatalogArtifact(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	tmp := t.TempDir()
	modelsDir := copyRepoCatalogToTemp(t, repoModelsDir, tmp)

	rawCat, err := readJSONObject(filepath.Join(modelsDir, "catalog.json"))
	if err != nil {
		t.Fatalf("read catalog.json: %v", err)
	}
	var targetRepo string
	for _, fam := range mapSlice(rawCat["models"]) {
		for _, art := range mapSlice(fam["artifacts"]) {
			if hf := asMap(asMap(art["sources"])["hf"]); hf != nil && asString(hf["repo"]) != "" {
				targetRepo = asString(hf["repo"])
				break
			}
		}
		if targetRepo != "" {
			break
		}
	}
	if targetRepo == "" {
		t.Fatal("expected at least one HF repo in repo catalog.json")
	}

	if _, _, err := AddSecurityAdvisory(AddSecurityAdvisoryOptions{
		ModelsDir: modelsDir,
		ID:        "EVO-SEC-TEST-2001",
		Platform:  "huggingface",
		Repo:      targetRepo,
		Vector:    "chat_template_injection",
		Summary:   "Test advisory targeting active catalog artifact.",
		Now:       func() time.Time { return time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatalf("AddSecurityAdvisory: %v", err)
	}

	rep, err := VerifyModelsDir(modelsDir)
	if err != nil {
		t.Fatalf("VerifyModelsDir: %v", err)
	}
	if len(rep.Errors) == 0 {
		t.Fatalf("expected VerifyModelsDir to fail when active catalog repo %q matches block advisory", targetRepo)
	}
	joined := strings.Join(rep.Errors, "\n")
	if !strings.Contains(joined, "EVO-SEC-TEST-2001") {
		t.Fatalf("expected advisory id in errors, got:\n%s", joined)
	}
}

func TestImportEvidenceRejectsSecurityOverride(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	tmp := t.TempDir()
	modelsDir := copyRepoCatalogToTemp(t, repoModelsDir, tmp)

	topLevelReport := filepath.Join(tmp, "top-override.json")
	writeTestJSON(t, topLevelReport, map[string]any{
		"security_override": true,
		"runs": []any{
			map[string]any{"model": "model-smollm2-135m"},
		},
	})
	if _, err := ImportEvidence(topLevelReport, ImportEvidenceOptions{ModelsDir: modelsDir}); err == nil || !strings.Contains(err.Error(), "security_override_not_allowed") {
		t.Fatalf("expected security_override_not_allowed for top-level override, got %v", err)
	}

	runDir := filepath.Join(tmp, "trial-run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(runDir, "preparation.json"), map[string]any{
		"kind":              "local-engine-candidate.v1",
		"security_override": true,
	})
	trialReport := filepath.Join(tmp, "trial-override.json")
	writeTestJSON(t, trialReport, map[string]any{
		"suite": "zh-core",
		"trials": []any{
			map[string]any{
				"model":    "model-smollm2-135m",
				"status":   "done",
				"run_path": runDir,
			},
		},
	})
	if _, err := ImportEvidence(trialReport, ImportEvidenceOptions{ModelsDir: modelsDir}); err == nil || !strings.Contains(err.Error(), "security_override_not_allowed") {
		t.Fatalf("expected security_override_not_allowed for companion preparation override, got %v", err)
	}
}

func TestVerifyModelsDirCatchesBlockedPolystrataGGUFSources(t *testing.T) {
	pol := modelguard.Policy{
		SchemaVersion: modelguard.PolicySchemaVersion,
		Definition:    modelguard.PolicyDefinition,
		Advisories: []modelguard.Advisory{
			{
				ID: "EVO-SEC-TEST-3001", Status: "active", Severity: modelguard.VerdictBlock, Scope: "repo",
				Platform: "huggingface", Repo: "EvilOrg/Poisoned-Poly-GGUF", Summary: "Blocked HF poly repo", AddedAt: "2026-12-28",
			},
			{
				ID: "EVO-SEC-TEST-3002", Status: "active", Severity: modelguard.VerdictBlock, Scope: "repo",
				Platform: "modelscope", Repo: "EvilMS/Poisoned-Poly-MS", Summary: "Blocked MS poly repo", AddedAt: "2026-12-28",
			},
			{
				ID: "EVO-SEC-TEST-3003", Status: "active", Severity: modelguard.VerdictBlock, Scope: "repo",
				Platform: "huggingface", Repo: "EvilOrg/Poisoned-Draft", Summary: "Blocked draft repo", AddedAt: "2026-12-28",
			},
		},
	}
	rawCat := map[string]any{
		"models": []any{
			map[string]any{
				"publisher": "SafeOrg",
				"artifacts": []any{
					map[string]any{
						"id": "poly-evil-hf",
						"sources": map[string]any{
							"polystrata": map[string]any{
								"family": "gemma4", "size": "UD-Q3_K_M", "engine_core": "strata-poly",
								"gguf_sources": map[string]any{
									"huggingface_repo":       "EvilOrg/Poisoned-Poly-GGUF",
									"modelscope_repo":        "EvilMS/Poisoned-Poly-MS",
									"draft_huggingface_repo": "EvilOrg/Poisoned-Draft",
									"filename":               "m.gguf",
								},
							},
						},
					},
				},
			},
		},
	}
	errs := validateCatalogAgainstSecurityPolicy(rawCat, pol)
	joined := strings.Join(errs, "\n")
	for _, want := range []string{"EVO-SEC-TEST-3001", "EVO-SEC-TEST-3002", "EVO-SEC-TEST-3003"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %s in polystrata security policy errors, got:\n%s", want, joined)
		}
	}
}
