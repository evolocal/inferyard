package modelguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"inferyard/internal/fileio"
)

const (
	maxPythonFileInspectBytes = 512 * 1024
	maxDirScanFiles           = 128
)

var pyDangerRules = []struct {
	name string
	re   *regexp.Regexp
}{
	{"subprocess", regexp.MustCompile(`(?m)\b(?:import\s+subprocess|from\s+subprocess\s+import|subprocess\.(?:Popen|run|call|check_output|check_call|getoutput))\b`)},
	{"os_exec", regexp.MustCompile(`(?m)\bos\.(?:system|popen|execv|execve|execl|execlp|execvp|execvpe|spawnl|spawnle|spawnv|spawnve)\s*\(`)},
	{"network", regexp.MustCompile(`(?m)\b(?:import\s+socket\b|from\s+socket\s+import\b|urllib\.request\.urlopen\b|requests\.(?:get|post|put|delete|patch|head|request|Session)\s*\(|http\.client\.(?:HTTPConnection|HTTPSConnection)\b|socket\.create_connection\b)`)},
	{"dynamic_eval", regexp.MustCompile(`(?m)(?:^|[^.\w])(?:eval|exec|__import__)\s*\(`)},
	{"ctypes_or_rmtree", regexp.MustCompile(`(?m)\b(?:import\s+ctypes\b|from\s+ctypes\s+import\b|shutil\.rmtree\s*\(|webbrowser\.open\s*\()`)},
}

func IsPickleMagicFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			guardLogger().Warn("open_pickle_candidate_failed", slog.String("path", path), slog.String("error", err.Error()))
		}
		return false
	}
	defer f.Close()
	var hdr [4]byte
	n, err := f.Read(hdr[:])
	if err != nil || n < 2 {
		return false
	}
	if n >= 4 && hdr[0] == 'P' && hdr[1] == 'K' && hdr[2] == 0x03 && hdr[3] == 0x04 {
		return true
	}
	return hdr[0] == 0x80 && hdr[1] >= 2 && hdr[1] <= 5
}

func isPickleCandidateName(base string) (candidate bool, isPt bool) {
	low := strings.ToLower(strings.TrimSpace(base))
	if strings.HasSuffix(low, ".pt") || strings.HasSuffix(low, ".pth") {
		return true, true
	}
	if strings.HasPrefix(low, "pytorch_model") && strings.HasSuffix(low, ".bin") {
		return true, false
	}
	return false, false
}

func AuditPythonBytes(raw []byte, subject string, hasAutoMap bool) []Finding {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > maxPythonFileInspectBytes {
		raw = raw[:maxPythonFileInspectBytes]
	}
	text := string(raw)
	for _, rule := range pyDangerRules {
		if loc := rule.re.FindStringIndex(text); loc != nil {
			lineNo, snippet := extractSnippetAroundOffset(text, loc[0], loc[1])
			return []Finding{{
				Code:     "malicious_python_code",
				Severity: VerdictBlock,
				Subject:  subject,
				Title:    fmt.Sprintf("Dangerous Python call (%s) in model directory", rule.name),
				Message:  fmt.Sprintf("Custom model script %s invokes %s, which may execute arbitrary code when loaded with trust_remote_code.", subject, rule.name),
				Snippet:  snippet,
				Line:     lineNo,
				Details:  map[string]any{"file": subject, "rule": rule.name, "has_auto_map": hasAutoMap},
			}}
		}
	}
	return nil
}

func detectDirectoryAutoMap(dir string) bool {
	for _, cfgName := range []string{"config.json", "tokenizer_config.json", "processor_config.json"} {
		cfgPath := filepath.Join(dir, cfgName)
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				guardLogger().Warn("read_model_config_failed", slog.String("path", cfgPath), slog.String("error", err.Error()))
			}
			continue
		}
		if len(raw) > maxTemplateInspectBytes {
			continue
		}
		var doc map[string]any
		if uErr := json.Unmarshal(raw, &doc); uErr != nil {
			guardLogger().Warn("parse_model_config_failed", slog.String("path", cfgPath), slog.String("error", uErr.Error()))
			continue
		}
		if doc["auto_map"] != nil || doc["model_file"] != nil {
			return true
		}
	}
	return false
}

func AuditDirectoryCode(dir string) []Finding {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || !fileio.IsDir(clean) {
		return nil
	}
	var (
		findings       []Finding
		pyFiles        []string
		pickleFiles    []string
		hasSafetensors bool
		scanned        int
	)
	hasAutoMap := detectDirectoryAutoMap(clean)

	walkErr := filepath.WalkDir(clean, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				guardLogger().Warn("walk_model_dir_failed", slog.String("path", p), slog.String("error", err.Error()))
			}
			return nil
		}
		if p == clean {
			return nil
		}
		rel, rErr := filepath.Rel(clean, p)
		if rErr != nil {
			return nil
		}
		depth := strings.Count(filepath.ToSlash(rel), "/")
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || name == "__pycache__" || depth >= 2 {
				return filepath.SkipDir
			}
			return nil
		}
		scanned++
		if scanned > maxDirScanFiles {
			return fs.SkipAll
		}
		low := strings.ToLower(name)
		switch {
		case strings.HasSuffix(low, ".safetensors"):
			hasSafetensors = true
		case strings.HasSuffix(low, ".py"):
			pyFiles = append(pyFiles, p)
		default:
			if cand, _ := isPickleCandidateName(low); cand {
				pickleFiles = append(pickleFiles, p)
			}
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) {
		guardLogger().Warn("walk_model_dir_aborted", slog.String("dir", clean), slog.String("error", walkErr.Error()))
	}

	maliciousPyFound := false
	for _, p := range pyFiles {
		info, err := os.Stat(p)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				guardLogger().Warn("stat_python_file_failed", slog.String("path", p), slog.String("error", err.Error()))
			}
			continue
		}
		if info.Size() <= 0 || info.Size() > maxPythonFileInspectBytes {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				guardLogger().Warn("read_python_file_failed", slog.String("path", p), slog.String("error", err.Error()))
			}
			continue
		}
		rel, _ := filepath.Rel(clean, p)
		if pf := AuditPythonBytes(raw, filepath.ToSlash(rel), hasAutoMap); len(pf) > 0 {
			maliciousPyFound = true
			findings = append(findings, pf...)
		}
	}

	if !maliciousPyFound && len(pyFiles) > 0 && hasAutoMap {
		names := make([]string, 0, len(pyFiles))
		for _, p := range pyFiles {
			if rel, err := filepath.Rel(clean, p); err == nil {
				names = append(names, filepath.ToSlash(rel))
			}
		}
		slices.Sort(names)
		findings = append(findings, Finding{
			Code:     "custom_python_code",
			Severity: VerdictWarn,
			Subject:  strings.Join(names, ", "),
			Title:    "Model directory includes custom Python tokenizer/processor scripts",
			Message:  "No dangerous OS/network calls were found, but loading this model executes local Python scripts referenced by auto_map.",
			Details:  map[string]any{"files": names, "has_auto_map": true},
		})
	}

	for _, p := range pickleFiles {
		_, isPt := isPickleCandidateName(filepath.Base(p))
		if !isPt && hasSafetensors {
			continue
		}
		if IsPickleMagicFile(p) {
			rel, _ := filepath.Rel(clean, p)
			findings = append(findings, Finding{
				Code:     "unsafe_pickle_weights",
				Severity: VerdictBlock,
				Subject:  filepath.ToSlash(rel),
				Title:    "Unsafe PyTorch pickle weight file detected",
				Message:  fmt.Sprintf("%s uses Python pickle serialization, which can execute arbitrary code on load. Prefer .safetensors or .gguf weights.", filepath.ToSlash(rel)),
				Details:  map[string]any{"file": filepath.ToSlash(rel)},
			})
		}
	}

	return findings
}
