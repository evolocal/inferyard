package core

import (
	"inferyard/internal/evidence"
	"inferyard/studio/internal/l10n"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

const (
	resourceWindow          = 600
	maxTotalResourceSamples = 1200
	modelDiscoveryEntries   = 4096
	modelDiscoveryDepth     = 4
)

func (a *aggregate) applyResourceMap(seq int64, m object) (ResourceSample, bool) {
	metric := str(text(m["metric_name"]))
	if metric != "system_mem_available" && metric != "service_rss" && metric != "temperature" && metric != "service_cpu_ticks" && metric != "service_gpu_memory" {
		return ResourceSample{}, false
	}
	if metric == "service_cpu_ticks" && m["capture"] != "periodic" {
		return ResourceSample{}, false
	}
	start, end := integer(m["read_started_ns"]), integer(m["read_finished_ns"])
	if start == nil || end == nil || *start < 0 || *end < *start {
		return ResourceSample{}, false
	}
	point := ResourceSample{
		Source: ResourceSource{
			Metric: metric, Collector: str(text(m["collector"])), Name: str(text(m["source"])),
			ClockID: str(text(m["clock_id"])), Unit: str(text(m["unit"])), Semantics: str(text(m["semantics"])),
		},
		Seq: seq, Utc: str(text(m["utc"])), ReadStartedNs: *start, ReadFinishedNs: *end,
		Phase: str(text(m["phase"])), RequestID: text(m["request_id"]),
		Value: number(m["value"]), MissingReason: text(m["missing_reason"]),
	}
	if metric == "service_cpu_ticks" {
		previous := a.cpuPrevious[point.Source]
		a.cpuPrevious[point.Source] = m
		point.Value, point.MissingReason = cpuPercent(m, previous, int64(a.resourceGap))
		point.Source.Metric, point.Source.Unit = "service_cpu_percent", "%"
	}
	if point.MissingReason != nil {
		point.Value = nil
	}
	if point.Phase == "baseline" && a.Progress.Done == 0 && a.Progress.CurrentCaseId == nil && a.stop == nil {
		if prev := str(a.Progress.Phase); prev != "formal" && prev != "finalizing" {
			a.Progress.Phase = ptr("baseline")
		}
	}
	return point, true
}

func (a *aggregate) resources(records []evidence.Record) []ResourceSample {
	points := []ResourceSample{}
	for _, r := range records {
		if pt, ok := a.applyResourceMap(r.Seq, document(r.Raw)); ok {
			points = append(points, pt)
		}
	}
	return points
}

func (a *aggregate) resourceMap(seq int64, m object) []ResourceSample {
	if pt, ok := a.applyResourceMap(seq, m); ok {
		return []ResourceSample{pt}
	}
	return nil
}

func scalarFieldEqual(a, b any) bool {
	if a == nil || b == nil {
		return false
	}
	if a == b {
		return true
	}
	fa, fb := number(a), number(b)
	return fa != nil && fb != nil && *fa == *fb
}

func cpuPercent(current, previous object, maximumGap int64) (*float64, *string) {
	missing := func(reason string) (*float64, *string) { return nil, ptr(reason) }
	if reason := text(current["missing_reason"]); reason != nil {
		return nil, reason
	}
	if previous == nil || previous["missing_reason"] != nil || previous["value"] == nil {
		return missing("baseline_required")
	}
	for _, k := range []string{"collector", "clock_id", "source", "server_pid", "process_start_ticks", "boot_id", "clock_ticks_per_second"} {
		if !scalarFieldEqual(current[k], previous[k]) {
			return missing("source_changed")
		}
	}
	v, old, hz := number(current["value"]), number(previous["value"]), number(current["clock_ticks_per_second"])
	start, end := number(current["read_started_ns"]), number(current["read_finished_ns"])
	oldStart, oldEnd := number(previous["read_started_ns"]), number(previous["read_finished_ns"])
	if v == nil || old == nil || hz == nil || *hz <= 0 || start == nil || end == nil || oldStart == nil || oldEnd == nil {
		return missing("invalid_counter")
	}
	if *end < *start || *oldEnd < *oldStart || *start < *oldEnd {
		return missing("overlapping_counter_reads")
	}
	if *v < *old {
		return missing("counter_reset")
	}
	for _, k := range []string{"user_ticks", "system_ticks"} {
		val, last := number(obj(current["raw_cpu"])[k]), number(obj(previous["raw_cpu"])[k])
		if val == nil || last == nil {
			return missing("invalid_counter")
		}
		if *val < *last {
			return missing("counter_reset")
		}
	}
	delta := (*start + *end - *oldStart - *oldEnd) / 2
	if delta <= 0 || delta > float64(maximumGap) {
		return missing("sampling_gap")
	}
	return ptr((*v - *old) / *hz / (delta / 1e9) * 100), nil
}

func appendResources(dst, points []ResourceSample) []ResourceSample {
	all := append(dst, points...)
	counts, keep := map[ResourceSource]int{}, make([]bool, len(all))
	kept := 0
	for i := len(all) - 1; i >= 0; i-- {
		if kept >= maxTotalResourceSamples {
			break
		}
		if counts[all[i].Source] >= resourceWindow {
			continue
		}
		counts[all[i].Source]++
		keep[i] = true
		kept++
	}
	retained := all[:0]
	for i, point := range all {
		if keep[i] {
			retained = append(retained, point)
		}
	}
	if cap(retained) > maxTotalResourceSamples*2 {
		shrunk := make([]ResourceSample, len(retained))
		copy(shrunk, retained)
		return shrunk
	}
	return retained
}

func scanDirectoryModels(root string) ([]registryEntry, *ApiError) {
	root, err := canonical(root)
	if err != nil || !filepath.IsAbs(root) {
		return nil, Err("model_discovery_unreadable")
	}
	hubRoots := hfHubCacheRoots()
	type directory struct {
		path  string
		depth int
	}
	pending, remaining, result := []directory{{root, 0}}, modelDiscoveryEntries, []registryEntry{}
	var failure *ApiError
	for len(pending) > 0 {
		next := pending[0]
		pending = pending[1:]
		f, err := os.Open(next.path)
		if err != nil {
			if !os.IsNotExist(err) {
				failure = Err("model_discovery_unreadable")
			}
			continue
		}
		entries, err := f.ReadDir(remaining + 1)
		f.Close()
		if err != nil && err != io.EOF {
			failure = Err("model_discovery_unreadable")
			continue
		}
		if len(entries) > remaining {
			return result, Err("model_discovery_limit")
		}
		remaining -= len(entries)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		allowed := allowedModelAncestors(root, next.path, hubRoots)
		config, tokenizer, weights, safe := false, false, false, true
		for _, entry := range entries {
			path := filepath.Join(next.path, entry.Name())
			if entry.Type()&os.ModeSymlink != 0 {
				if _, ok := resolveAllowedModelSymlink(path, allowed); !ok {
					safe = false
					continue
				}
				config, tokenizer, weights = markModelEntry(entry.Name(), config, tokenizer, weights)
				continue
			}
			// next.path is already a canonical non-symlink directory within root, and entry is not a symlink.
			if !withinCanonicalDir(root, path) {
				safe = false
				continue
			}
			if entry.IsDir() {
				if next.depth < modelDiscoveryDepth && !skipModelDirectory(entry.Name()) {
					pending = append(pending, directory{path, next.depth + 1})
				}
				continue
			}
			if entry.Type().IsRegular() {
				config, tokenizer, weights = markModelEntry(entry.Name(), config, tokenizer, weights)
			}
		}
		if config && tokenizer && weights && safe {
			result = append(result, registryEntry{path: next.path, source: l10n.TR("core.registry.source.model_directory"), model: ModelAsset{Format: "directory", Available: true}})
		}
	}
	return result, failure
}

func markModelEntry(entryName string, config, tokenizer, weights bool) (bool, bool, bool) {
	name := strings.ToLower(entryName)
	return config || name == "config.json",
		tokenizer || name == "tokenizer.json" || name == "tokenizer.model" || name == "tiktoken.model" || name == "tokenizer_config.json",
		weights || strings.HasSuffix(name, ".safetensors") || (strings.HasPrefix(name, "pytorch_model") && strings.HasSuffix(name, ".bin"))
}

func resolveAllowedModelSymlink(path string, allowed []string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	if slices.ContainsFunc(allowed, func(ancestor string) bool { return withinCanonicalDir(ancestor, resolved) }) {
		return resolved, true
	}
	return "", false
}

func withinCanonicalDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func hfHubCacheRoots() []string {
	var candidates []string
	if hub := os.Getenv("HF_HUB_CACHE"); hub != "" {
		candidates = append(candidates, hub)
	}
	if hfHome := os.Getenv("HF_HOME"); hfHome != "" {
		candidates = append(candidates, filepath.Join(hfHome, "hub"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".cache", "huggingface", "hub"))
	}
	seen, roots := map[string]bool{}, make([]string, 0, len(candidates))
	for _, c := range candidates {
		resolved, err := filepath.EvalSymlinks(c)
		if err != nil {
			continue
		}
		if info, err := os.Stat(resolved); err == nil && info.IsDir() && !seen[resolved] {
			seen[resolved] = true
			roots = append(roots, resolved)
		}
	}
	return roots
}

func allowedModelAncestors(root, dir string, hubRoots []string) []string {
	allowed := append([]string{root, dir}, hubRoots...)
	for cur := dir; ; {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		if strings.HasPrefix(filepath.Base(cur), "models--") && withinCanonicalDir(filepath.Join(cur, "snapshots"), dir) {
			if resolved, err := filepath.EvalSymlinks(filepath.Join(cur, "blobs")); err == nil {
				if info, err := os.Stat(resolved); err == nil && info.IsDir() {
					allowed = append(allowed, resolved)
				}
			}
			return append(allowed, cur)
		}
		cur = parent
	}
	return allowed
}

func skipModelDirectory(name string) bool {
	return strings.HasPrefix(name, ".") || name == "venv" || name == "env" || name == "node_modules" || name == "site-packages" || name == "__pycache__"
}
