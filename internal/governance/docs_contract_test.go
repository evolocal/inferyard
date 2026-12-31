package governance

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	docHexColorRE   = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	docUnitNumberRE = regexp.MustCompile(`\b\d+(?:\.\d+)?(?:px|rem|ms|fps)\b`)
	docCodePathRE   = regexp.MustCompile(`\b(?:cmd|internal|studio/internal|studio/cmd|benchmarks|models|schemas|scripts|tools)/`)
	docPortOrMiseRE = regexp.MustCompile(`\b(?:11435|11445)\b|\bmise run\b`)
	mdLinkRE        = regexp.MustCompile(`!?\[[^\]]*\]\(([^)]+)\)`)
	htmlHrefRE      = regexp.MustCompile(`href="([^"]+)"`)
)

func TestGovernanceAndTopologyFilesExist(t *testing.T) {
	root := repoRoot(t)
	for _, rel := range []string{
		"MAINTENANCE.md",
		"AGENTS.md",
		"DESIGN.md",
		"CONTRIBUTING.md",
		".github/PULL_REQUEST_TEMPLATE.md",
		"report/glossary.md",
		"topology/topology.json",
		"topology/topology.schema.json",
	} {
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || info.IsDir() {
			t.Errorf("required governance file missing: %s", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "studio", "DESIGN_SHELL.md")); !os.IsNotExist(err) {
		t.Errorf("redundant studio/DESIGN_SHELL.md must be deleted")
	}
}

func TestGovernanceDocsHaveZeroCodeIntersection(t *testing.T) {
	root := repoRoot(t)
	caps := map[string]int{
		"MAINTENANCE.md":  80,
		"AGENTS.md":       55,
		"DESIGN.md":       60,
		"CONTRIBUTING.md": 45,
	}
	checks := []struct {
		label string
		re    *regexp.Regexp
	}{
		{"hex color literal", docHexColorRE},
		{"numeric px/rem/ms/fps spec", docUnitNumberRE},
		{"source directory path", docCodePathRE},
		{"gateway port or mise run command", docPortOrMiseRE},
	}

	for rel, maxLines := range caps {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if lines := countLines(raw); lines > maxLines {
			t.Errorf("%s has %d lines, exceeds cap %d", rel, lines, maxLines)
		}
		for idx, line := range strings.Split(string(raw), "\n") {
			for _, chk := range checks {
				if match := chk.re.FindString(line); match != "" {
					t.Errorf("%s:%d leaks %s (%q)", rel, idx+1, chk.label, match)
				}
			}
		}
	}
}

func stripMarkdownFences(src string) []string {
	lines := strings.Split(src, "\n")
	out := make([]string, len(lines))
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if !inFence {
			out[i] = line
		}
	}
	return out
}

func extractRelativeTargets(line string) []string {
	var targets []string
	for _, m := range mdLinkRE.FindAllStringSubmatch(line, -1) {
		if len(m) > 1 {
			targets = append(targets, strings.TrimSpace(m[1]))
		}
	}
	for _, m := range htmlHrefRE.FindAllStringSubmatch(line, -1) {
		if len(m) > 1 {
			targets = append(targets, strings.TrimSpace(m[1]))
		}
	}
	return targets
}

func TestMarkdownRelativeLinksResolve(t *testing.T) {
	root := repoRoot(t)
	docs := []string{
		"MAINTENANCE.md",
		"AGENTS.md",
		"DESIGN.md",
		"CONTRIBUTING.md",
		"README.md",
		"README.zh-CN.md",
		"studio/README.md",
		"tools/README.md",
		"benchmarks/README.md",
	}
	for _, rel := range docs {
		full := filepath.Join(root, filepath.FromSlash(rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		baseDir := filepath.Dir(full)
		for idx, line := range stripMarkdownFences(string(raw)) {
			for _, rawTarget := range extractRelativeTargets(line) {
				target := strings.Trim(rawTarget, "<>")
				if sp := strings.IndexAny(target, " \t"); sp > 0 {
					target = target[:sp]
				}
				if target == "" || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "mailto:") {
					continue
				}
				pathOnly, _, _ := strings.Cut(target, "#")
				if pathOnly == "" {
					continue
				}
				if unescaped, err := url.PathUnescape(pathOnly); err == nil {
					pathOnly = unescaped
				}
				resolved := filepath.Join(baseDir, filepath.FromSlash(pathOnly))
				if _, err := os.Stat(resolved); err != nil {
					t.Errorf("%s:%d broken relative link %q (resolved %s)", rel, idx+1, rawTarget, resolved)
				}
			}
		}
	}
}

func TestAIContributionContract(t *testing.T) {
	root := repoRoot(t)
	contributing, err := os.ReadFile(filepath.Join(root, "CONTRIBUTING.md"))
	if err != nil {
		t.Fatalf("read CONTRIBUTING.md: %v", err)
	}
	contributingText := string(contributing)
	for _, required := range []string{
		"## AI-Assisted Contributions",
		".github/PULL_REQUEST_TEMPLATE.md",
		"AI Disclosure",
	} {
		if !strings.Contains(contributingText, required) {
			t.Errorf("CONTRIBUTING.md missing required AI contribution marker %q", required)
		}
	}

	prTemplate, err := os.ReadFile(filepath.Join(root, ".github", "PULL_REQUEST_TEMPLATE.md"))
	if err != nil {
		t.Fatalf("read .github/PULL_REQUEST_TEMPLATE.md: %v", err)
	}
	prText := string(prTemplate)
	for _, required := range []string{
		"Never remove the AI disclosure",
		"## AI Disclosure",
		"- Tool and model:",
		"- Used for:",
		"- [ ] A human read every line of this change and can explain it.",
	} {
		if !strings.Contains(prText, required) {
			t.Errorf(".github/PULL_REQUEST_TEMPLATE.md missing required AI disclosure marker %q", required)
		}
	}
}

func TestStudioUIScreenshotPRContract(t *testing.T) {
	root := repoRoot(t)
	contributing, err := os.ReadFile(filepath.Join(root, "CONTRIBUTING.md"))
	if err != nil {
		t.Fatalf("read CONTRIBUTING.md: %v", err)
	}
	contributingText := string(contributing)
	for _, required := range []string{
		"Studio UI",
		"screenshots",
	} {
		if !strings.Contains(contributingText, required) {
			t.Errorf("CONTRIBUTING.md missing Studio UI screenshot requirement marker %q", required)
		}
	}

	agents, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	agentsText := string(agents)
	for _, required := range []string{
		"Studio UI",
		"截图",
	} {
		if !strings.Contains(agentsText, required) {
			t.Errorf("AGENTS.md missing Studio UI screenshot requirement marker %q", required)
		}
	}

	prTemplate, err := os.ReadFile(filepath.Join(root, ".github", "PULL_REQUEST_TEMPLATE.md"))
	if err != nil {
		t.Fatalf("read .github/PULL_REQUEST_TEMPLATE.md: %v", err)
	}
	prText := string(prTemplate)
	for _, required := range []string{
		"## Studio UI Screenshots",
		"Attached screenshots of all changed Studio UI views/states",
	} {
		if !strings.Contains(prText, required) {
			t.Errorf(".github/PULL_REQUEST_TEMPLATE.md missing Studio UI screenshot marker %q", required)
		}
	}
}
