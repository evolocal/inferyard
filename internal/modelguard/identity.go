package modelguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const maxSourceJSONBytes = 256 * 1024

func ExtractRepoAndPublisher(raw string) (platform, repo, publisher string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", ""
	}
	if !strings.Contains(trimmed, "://") {
		low := strings.ToLower(trimmed)
		clean := trimmed
		p := ""
		switch {
		case strings.HasPrefix(low, "hf.co/"):
			clean = trimmed[len("hf.co/"):]
			p = "huggingface"
		case strings.HasPrefix(low, "huggingface.co/"):
			clean = trimmed[len("huggingface.co/"):]
			p = "huggingface"
		case strings.HasPrefix(low, "hf-mirror.com/"):
			clean = trimmed[len("hf-mirror.com/"):]
			p = "huggingface"
		case strings.HasPrefix(low, "modelscope.cn/"):
			clean = trimmed[len("modelscope.cn/"):]
			p = "modelscope"
		}
		if colon := strings.IndexByte(clean, ':'); colon > 0 {
			clean = clean[:colon]
		}
		parts := strings.Split(strings.Trim(clean, "/"), "/")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return p, parts[0] + "/" + parts[1], parts[0]
		}
		return "", "", ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", ""
	}
	host := strings.ToLower(u.Hostname())
	segs := make([]string, 0, 6)
	for _, seg := range strings.Split(strings.Trim(u.Path, "/"), "/") {
		if seg != "" {
			segs = append(segs, seg)
		}
	}
	switch {
	case host == "huggingface.co" || host == "hf-mirror.com" || host == "hf.co":
		platform = "huggingface"
		if len(segs) >= 2 && segs[0] != "api" {
			return platform, segs[0] + "/" + segs[1], segs[0]
		}
		if len(segs) >= 4 && segs[0] == "api" && segs[1] == "models" {
			return platform, segs[2] + "/" + segs[3], segs[2]
		}
	case host == "modelscope.cn":
		platform = "modelscope"
		if len(segs) >= 3 && segs[0] == "models" {
			return platform, segs[1] + "/" + segs[2], segs[1]
		}
		if len(segs) >= 5 && segs[0] == "api" && segs[2] == "models" {
			return platform, segs[3] + "/" + segs[4], segs[3]
		}
	}
	return platform, "", ""
}

func MatchAdvisory(id SourceIdentity, policy Policy) []Finding {
	pol := effectivePolicy(policy)
	platform := strings.ToLower(strings.TrimSpace(id.Platform))
	repo := strings.Trim(strings.TrimSpace(id.Repo), "/")
	pub := strings.TrimSpace(id.Publisher)
	rev := strings.ToLower(strings.TrimSpace(id.Revision))
	tplSHA := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(id.TemplateSHA256, "sha256:")))
	fileSHAs := normalizeHexSlice(id.FileSHA256s)

	if uPlat, uRepo, uPub := ExtractRepoAndPublisher(id.SourceURL); uRepo != "" {
		if platform == "" {
			platform = uPlat
		}
		if repo == "" {
			repo = uRepo
		}
		if pub == "" {
			pub = uPub
		}
	}
	if repo == "" && id.ModelName != "" {
		if nPlat, nRepo, nPub := ExtractRepoAndPublisher(id.ModelName); nRepo != "" {
			if platform == "" {
				platform = nPlat
			}
			repo = nRepo
			if pub == "" {
				pub = nPub
			}
		}
	}
	if pub == "" && strings.Contains(repo, "/") {
		pub, _, _ = strings.Cut(repo, "/")
	}

	var findings []Finding
	seen := map[string]bool{}
	for _, adv := range pol.Advisories {
		if adv.Status != "active" {
			continue
		}
		if adv.Platform != "" && platform != "" && !strings.EqualFold(adv.Platform, platform) {
			if adv.Scope != "sha256" && adv.Scope != "template_sha256" {
				continue
			}
		}
		matched, code, subject := matchSingleAdvisory(adv, repo, pub, rev, fileSHAs, tplSHA)
		if !matched || seen[adv.ID] {
			continue
		}
		seen[adv.ID] = true
		sev := adv.Severity
		if sev == "" {
			sev = VerdictBlock
		}
		findings = append(findings, Finding{
			Code:         code,
			Severity:     sev,
			Subject:      subject,
			Title:        fmt.Sprintf("Blocked by security advisory %s", adv.ID),
			Message:      adv.Summary,
			AdvisoryID:   adv.ID,
			EvidenceURLs: slices.Clone(adv.EvidenceURLs),
			Details: map[string]any{
				"advisory_id": adv.ID,
				"scope":       adv.Scope,
				"vector":      adv.Vector,
				"repo":        adv.Repo,
				"platform":    adv.Platform,
				"added_at":    adv.AddedAt,
			},
		})
	}
	return findings
}

func matchSingleAdvisory(adv Advisory, repo, pub, rev string, fileSHAs []string, tplSHA string) (bool, string, string) {
	switch adv.Scope {
	case "repo":
		if repo != "" && strings.EqualFold(repo, adv.Repo) {
			return true, "advisory_blocked_repo", repo
		}
	case "revision":
		if repo != "" && strings.EqualFold(repo, adv.Repo) && rev != "" && strings.EqualFold(rev, adv.Revision) {
			return true, "advisory_blocked_revision", repo + "@" + rev
		}
	case "publisher":
		if pub != "" && strings.EqualFold(pub, adv.Publisher) {
			return true, "advisory_blocked_publisher", pub
		}
	case "sha256":
		for _, h := range fileSHAs {
			if slices.Contains(adv.SHA256, h) {
				return true, "advisory_blocked_sha256", h
			}
		}
	case "template_sha256":
		if tplSHA != "" && slices.Contains(adv.TemplateSHA256, tplSHA) {
			return true, "advisory_blocked_template", tplSHA
		}
	}
	return false, "", ""
}

func ReadSourceIdentityFromDir(modelPath string) SourceIdentity {
	var id SourceIdentity
	clean := filepath.Clean(strings.TrimSpace(modelPath))
	if clean == "" || clean == "." {
		return id
	}
	dir := clean
	if info, err := os.Stat(clean); err == nil && !info.IsDir() {
		dir = filepath.Dir(clean)
		base := filepath.Base(clean)
		if rest, ok := strings.CutPrefix(strings.ToLower(base), "sha256-"); ok && sha256HexRE.MatchString(rest) {
			id.FileSHA256s = append(id.FileSHA256s, rest)
		}
	}
	if repo, rev, ok := inferHFSnapshotRepo(dir); ok {
		id.Platform = "huggingface"
		id.Repo = repo
		id.Revision = rev
	}
	srcPath := filepath.Join(dir, "source.json")
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			guardLogger().Warn("read_source_json_failed", slog.String("path", srcPath), slog.String("error", err.Error()))
		}
	} else if len(raw) <= maxSourceJSONBytes {
		var doc map[string]any
		if uErr := json.Unmarshal(raw, &doc); uErr != nil {
			guardLogger().Warn("parse_source_json_failed", slog.String("path", srcPath), slog.String("error", uErr.Error()))
		} else {
			applySourceJSONFields(&id, doc)
		}
	}
	if id.Publisher == "" && strings.Contains(id.Repo, "/") {
		id.Publisher, _, _ = strings.Cut(id.Repo, "/")
	}
	id.FileSHA256s = normalizeHexSlice(id.FileSHA256s)
	return id
}

func applySourceJSONFields(id *SourceIdentity, doc map[string]any) {
	if p, _ := doc["platform"].(string); p != "" {
		id.Platform = strings.ToLower(strings.TrimSpace(p))
	}
	if r, _ := doc["repository"].(string); r != "" {
		id.Repo = strings.Trim(strings.TrimSpace(r), "/")
	}
	if r, _ := doc["revision"].(string); r != "" {
		id.Revision = strings.ToLower(strings.TrimSpace(r))
	}
	if u, _ := doc["source_url"].(string); u != "" {
		id.SourceURL = strings.TrimSpace(u)
	}
	if s, _ := doc["sha256"].(string); s != "" {
		id.FileSHA256s = append(id.FileSHA256s, s)
	}
	if s, _ := doc["primary_sha256"].(string); s != "" {
		id.FileSHA256s = append(id.FileSHA256s, s)
	}
	if shards, ok := doc["shards"].([]any); ok {
		for _, el := range shards {
			if m, ok := el.(map[string]any); ok {
				if s, _ := m["sha256"].(string); s != "" {
					id.FileSHA256s = append(id.FileSHA256s, s)
				}
			}
		}
	}
}

func inferHFSnapshotRepo(dir string) (repo, rev string, ok bool) {
	cur := filepath.Clean(dir)
	for depth := 0; depth < 3; depth++ {
		parent := filepath.Dir(cur)
		if strings.EqualFold(filepath.Base(parent), "snapshots") {
			repoDir := filepath.Base(filepath.Dir(parent))
			if rest, has := strings.CutPrefix(repoDir, "models--"); has {
				if org, name, hasSep := strings.Cut(rest, "--"); hasSep && org != "" && name != "" {
					return org + "/" + name, filepath.Base(cur), true
				}
			}
		}
		if parent == cur {
			break
		}
		cur = parent
	}
	return "", "", false
}
