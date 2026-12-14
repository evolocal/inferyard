package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestFetchDarwinOMLXReleaseSkipsRCAndMatchesPythonMinorWheel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/jundot/omlx/releases" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"tag_name":   "v0.8.6rc1",
				"html_url":   "https://github.com/jundot/omlx/releases/tag/v0.8.6rc1",
				"draft":      false,
				"prerelease": false, // jundot/omlx tags RCs with prerelease=false
				"assets": []map[string]any{{
					"name":                 "omlx-0.8.6rc1-cp312-cp312-macosx_15_0_universal2.whl",
					"browser_download_url": "https://github.com/jundot/omlx/releases/download/v0.8.6rc1/omlx-0.8.6rc1-cp312-cp312-macosx_15_0_universal2.whl",
					"size":                 41000000,
				}},
			},
			{
				"tag_name":   "v0.8.7-beta.1",
				"html_url":   "https://github.com/jundot/omlx/releases/tag/v0.8.7-beta.1",
				"draft":      false,
				"prerelease": true,
				"assets": []map[string]any{{
					"name":                 "omlx-0.8.7b1-cp312-cp312-macosx_15_0_universal2.whl",
					"browser_download_url": "https://github.com/jundot/omlx/releases/download/v0.8.7-beta.1/omlx-0.8.7b1-cp312-cp312-macosx_15_0_universal2.whl",
					"size":                 41000000,
				}},
			},
			{
				"tag_name":   "v0.8.6",
				"html_url":   "https://github.com/jundot/omlx/releases/tag/v0.8.6",
				"draft":      false,
				"prerelease": false,
				"assets": []map[string]any{
					{
						"name":                 "omlx-0.8.6-cp313-cp313-macosx_15_0_universal2.whl",
						"browser_download_url": "https://github.com/jundot/omlx/releases/download/v0.8.6/omlx-0.8.6-cp313-cp313-macosx_15_0_universal2.whl",
						"size":                 42000000,
					},
					{
						"name":                 "omlx-0.8.6-cp312-cp312-macosx_15_0_universal2.whl",
						"browser_download_url": "https://github.com/jundot/omlx/releases/download/v0.8.6/omlx-0.8.6-cp312-cp312-macosx_15_0_universal2.whl",
						"size":                 42100000,
					},
				},
			},
			{
				"tag_name":   "v0.8.5",
				"html_url":   "https://github.com/jundot/omlx/releases/tag/v0.8.5",
				"draft":      false,
				"prerelease": false,
				"assets": []map[string]any{{
					"name":                 "omlx-0.8.5-cp312-cp312-macosx_15_0_universal2.whl",
					"browser_download_url": "https://github.com/jundot/omlx/releases/download/v0.8.5/omlx-0.8.5-cp312-cp312-macosx_15_0_universal2.whl",
					"size":                 41764404,
				}},
			},
		})
	}))
	defer srv.Close()

	m := newEngineUpdateManager(nil, EngineUpdateOptions{
		HTTPClient:        srv.Client(),
		GitHubAPIBase:     srv.URL,
		Platform:          "darwin/arm64",
		AllowInsecureHTTP: true,
	})
	rel, err := m.fetchDarwinOMLXRelease(context.Background(), srv.Client(), "omlx:darwin/arm64:cp312", "12")
	if err != nil {
		t.Fatalf("fetchDarwinOMLXRelease failed: %v", err)
	}
	wantURL := "https://github.com/jundot/omlx/releases/download/v0.8.6/omlx-0.8.6-cp312-cp312-macosx_15_0_universal2.whl"
	if rel.Version != "0.8.6" || rel.Distribution != "GitHub" || !slices.Equal(rel.WheelURLs, []string{wantURL}) {
		t.Fatalf("unexpected oMLX release: %+v", rel)
	}

	// Verify venv upgrade action on managed venv and brew upgrade hint on Homebrew path.
	venvDir := filepath.Join(t.TempDir(), "omlx-0.8.5")
	pyPath := filepath.Join(venvDir, "venv", "bin", "python3")
	if runtime.GOOS == "windows" {
		pyPath = filepath.Join(venvDir, "venv", "Scripts", "python.exe")
	}
	mustWriteFile(t, pyPath, []byte("#!/bin/sh\n"), 0o700)
	distInfo := filepath.Join(venvDir, "venv", "lib", "python3.12", "site-packages", "omlx-0.8.5.dist-info", "METADATA")
	mustWriteFile(t, distInfo, []byte("Metadata-Version: 2.1\nName: omlx\nVersion: 0.8.5\n"), 0o600)
	instPath := filepath.Join(venvDir, "installation.json")
	mustWriteJSON(t, instPath, map[string]any{"definition": "local-engine-installation.v1", "family": "omlx", "executable": pyPath}, 0o600)

	entry := registryEntry{
		path: instPath, rawPath: instPath, installation: instPath, family: "omlx",
		engine: EngineAsset{Name: "oMLX · 0.8.5", Family: "omlx", Path: instPath},
	}
	if ver := readVenvPackageVersion(entry, "omlx"); ver != "0.8.5" {
		t.Fatalf("readVenvPackageVersion(omlx) = %q, want 0.8.5", ver)
	}

	updates := evaluateEngineUpdates(engineUpdateEvalInput{
		engines:       []registryEntry{entry},
		versionByName: map[string]string{entry.engine.Name: "0.8.5"},
		checks:        EngineCheckOverview{Engines: map[string]EngineEligibility{entry.engine.Name: {State: EngineCheckEligible, Family: "omlx"}}},
		remote:        map[string]remoteEngineRelease{"omlx:darwin/arm64:cp312": rel},
		platform:      "darwin/arm64", defaultVLLMPyMinor: "12",
	})
	info, ok := updates[entry.engine.Name]
	if !ok || !info.HasUpdate || info.LatestVersion != "0.8.6" || info.Action != EngineUpdateActionVenv || !slices.Equal(info.WheelURLs, []string{wantURL}) {
		t.Fatalf("unexpected oMLX venv update info: ok=%v info=%+v", ok, info)
	}

	brewInst := filepath.Join(t.TempDir(), "brew-omlx.json")
	mustWriteJSON(t, brewInst, map[string]any{"definition": "local-engine-installation.v1", "family": "omlx", "executable": "/opt/homebrew/bin/omlx"}, 0o600)
	brewEntry := registryEntry{
		path: brewInst, rawPath: brewInst, installation: brewInst, family: "omlx",
		engine: EngineAsset{Name: "oMLX · brew", Family: "omlx", Path: brewInst, Version: "0.8.5", Python: "3.12"},
	}
	brewUpdates := evaluateEngineUpdates(engineUpdateEvalInput{
		engines:       []registryEntry{brewEntry},
		versionByName: map[string]string{brewEntry.engine.Name: "0.8.5"},
		remote:        map[string]remoteEngineRelease{"omlx:darwin/arm64:cp312": rel},
		platform:      "darwin/arm64", defaultVLLMPyMinor: "12",
	})
	if brewInfo := brewUpdates[brewEntry.engine.Name]; !brewInfo.HasUpdate || brewInfo.Action != EngineUpdateActionDrawer || brewInfo.HintCommand != "brew upgrade omlx" {
		t.Fatalf("unexpected Homebrew oMLX update info: %+v", brewInfo)
	}
}
