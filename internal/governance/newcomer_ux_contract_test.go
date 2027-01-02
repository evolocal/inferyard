package governance

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	localGatewayDefaultPortRE = regexp.MustCompile(`LocalGatewayDefaultPort[^=\n]*=\s*(\d+)`)
	localeGatewayURLPortRE    = regexp.MustCompile(`127\.0\.0\.1:(\d+)/v1`)
)

func TestStudioLocalesMatchLocalGatewayDefaultPort(t *testing.T) {
	root := repoRoot(t)
	servicesRaw, err := os.ReadFile(filepath.Join(root, "studio", "internal", "core", "services.go"))
	if err != nil {
		t.Fatalf("read studio/internal/core/services.go: %v", err)
	}
	match := localGatewayDefaultPortRE.FindStringSubmatch(string(servicesRaw))
	if len(match) < 2 {
		t.Fatal("failed to locate LocalGatewayDefaultPort constant in studio/internal/core/services.go")
	}
	expectedPort := match[1]

	localesDir := filepath.Join(root, "studio", "internal", "l10n", "locales")
	err = filepath.WalkDir(localesDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return walkErr
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			return rErr
		}
		rel, _ := filepath.Rel(root, path)
		for _, m := range localeGatewayURLPortRE.FindAllStringSubmatch(string(raw), -1) {
			if len(m) >= 2 && m[1] != expectedPort {
				t.Errorf("%s advertises local gateway port %s, want LocalGatewayDefaultPort %s", rel, m[1], expectedPort)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk studio locales: %v", err)
	}
}

func TestREADMEQuickStartCoversOneShotEvalWithoutMissingPlanFiles(t *testing.T) {
	root := repoRoot(t)
	for _, rel := range []string{"README.md", "README.zh-CN.md"} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		text := string(raw)
		if !strings.Contains(text, "inferyard eval ") {
			t.Errorf("%s must document the one-shot newcomer command `inferyard eval`", rel)
		}
		if !strings.Contains(text, "inferyard device-check") {
			t.Errorf("%s must document `inferyard device-check` in Quick Start", rel)
		}
		qsIdx := strings.Index(text, "### Headless")
		if qsIdx < 0 {
			qsIdx = strings.Index(text, "### 无头服务器")
		}
		if qsIdx < 0 {
			t.Fatalf("%s missing headless quick start section", rel)
		}
		nextSec := strings.Index(text[qsIdx+10:], "\n## ")
		quickStartBody := text[qsIdx:]
		if nextSec > 0 {
			quickStartBody = text[qsIdx : qsIdx+10+nextSec]
		}
		firstFenceStart := strings.Index(quickStartBody, "```sh")
		if firstFenceStart >= 0 {
			afterInstall := quickStartBody[firstFenceStart+5:]
			secondFenceStart := strings.Index(afterInstall, "```sh")
			if secondFenceStart >= 0 {
				cmdBlock := afterInstall[secondFenceStart+5:]
				if endIdx := strings.Index(cmdBlock, "```"); endIdx > 0 {
					cmdBlock = cmdBlock[:endIdx]
				}
				if strings.Contains(cmdBlock, "matrix run --plan ./matrix-plan.json") {
					t.Errorf("%s headless quick start code block should not lead newcomers to non-existent `./matrix-plan.json`", rel)
				}
			}
		}
	}
}

func TestStudioSettingsPathsMatchActualSettingsNavigation(t *testing.T) {
	root := repoRoot(t)
	stalePaths := []string{
		"Settings → General → Command-Line Tool",
		"设置 → 通用 → 命令行工具",
		"Settings -> CLI",
		"Settings -> Updates",
	}
	files := []string{
		"README.md",
		"README.zh-CN.md",
		"scripts/install.sh",
		"scripts/install.ps1",
		"cmd/inferyard/maintenance.go",
	}
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		text := string(raw)
		for _, stale := range stalePaths {
			if strings.Contains(text, stale) {
				t.Errorf("%s references stale Studio settings path %q (actual path is Settings -> Desktop & Background -> Command-Line Tool / Software Update)", rel, stale)
			}
		}
	}
}
