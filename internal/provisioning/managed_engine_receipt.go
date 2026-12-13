package provisioning

import (
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// ManagedEngineReceiptName is the unified receipt filename written inside managed engine dirs.
	ManagedEngineReceiptName = ".inferyard-managed-engine.json"
	// ManagedEngineDefinition is the schema tag for .inferyard-managed-engine.json.
	ManagedEngineDefinition = "inferyard-managed-engine.v1"
	// ManagedVenvInstallMode marks a Python venv engine installation.
	ManagedVenvInstallMode = "managed_venv"
	// ManagedBinaryInstallMode marks a binary engine installation.
	ManagedBinaryInstallMode = "binary"

	maxManagedReceiptBytes = 1 << 20
)

var (
	receiptReleaseTagRE = regexp.MustCompile(`(?i)/releases/download/([^/?#]+)/`)
	receiptPrismVerRE   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(prism-b\d{3,6}(?:-[0-9a-f]{6,40})?)(?:$|[^a-z0-9])`)
	receiptBuildVerRE   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(b\d{3,6})(?:$|[^a-z0-9])`)
	receiptSemverRE     = regexp.MustCompile(`(?:^|[^a-z0-9])v?(\d+\.\d+\.\d+(?:[.+_-][0-9A-Za-z]+)*)(?:$|[^a-z0-9])`)
	receiptPkgPinRE     = regexp.MustCompile(`^\s*([A-Za-z0-9_.-]+)(?:\[[^\]]*\])?\s*==\s*([0-9A-Za-z._+-]+)`)
	receiptWheelNameRE  = regexp.MustCompile(`^([A-Za-z0-9_]+)-([0-9][0-9A-Za-z._+-]*?)-`)

	managedFamilyDistNames = map[string]map[string]bool{
		"mlx-lm": {"mlx_lm": true},
		"vllm":   {"vllm": true},
		"omlx":   {"omlx": true},
	}
	managedVenvFamilies = map[string]string{
		"mlx-lm": "mlx-lm",
		"vllm":   "vllm",
		"omlx":   "omlx",
	}
)

// ManagedEngineReceiptOptions holds fields written to .inferyard-managed-engine.json.
type ManagedEngineReceiptOptions struct {
	Family      string
	InstallMode string
	Version     string
	ReleaseID   string
	BuildID     string
	SourceURL   string
	InstalledAt string
}

// SanitizeReceiptSourceURL strips credentials, query string, and fragment from HTTP(S) URLs.
func SanitizeReceiptSourceURL(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	parsed, err := url.Parse(text)
	if err != nil {
		return text
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return text
	}
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if port != "" {
		if p, pErr := strconv.Atoi(port); pErr != nil || p < 0 || p > 65535 {
			port = ""
		}
	}
	netloc := host
	if port != "" {
		netloc = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		netloc = "[" + host + "]"
	}
	return scheme + "://" + netloc + parsed.EscapedPath()
}

func matchesManagedFamilyDist(distName, family string) bool {
	fam := strings.ToLower(strings.TrimSpace(family))
	if fam == "" {
		return true
	}
	allowed, ok := managedFamilyDistNames[fam]
	if !ok {
		return true
	}
	return allowed[strings.ReplaceAll(strings.ToLower(strings.TrimSpace(distName)), "-", "_")]
}

func wheelMatchesManagedFamily(wheel, family string) bool {
	w := strings.TrimSpace(wheel)
	if w == "" {
		return false
	}
	wheelName := filepath.Base(w)
	if u, err := url.Parse(w); err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
		wheelName = path.Base(u.Path)
	}
	m := receiptWheelNameRE.FindStringSubmatch(wheelName)
	return len(m) > 2 && matchesManagedFamilyDist(m[1], family)
}

// InferManagedVersion extracts a best-effort version string from explicit/source/wheel/package/dir hints.
func InferManagedVersion(
	family, explicit, sourceURL string, packages, wheelURLs []string, fallbackName string,
) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}
	if strings.TrimSpace(sourceURL) != "" {
		cleanURL := SanitizeReceiptSourceURL(sourceURL)
		if m := receiptReleaseTagRE.FindStringSubmatch(cleanURL); len(m) > 1 {
			if tag := strings.TrimSpace(m[1]); tag != "" {
				return tag
			}
		}
		for _, re := range []*regexp.Regexp{receiptPrismVerRE, receiptBuildVerRE, receiptSemverRE} {
			if m := re.FindStringSubmatch(cleanURL); len(m) > 1 {
				return m[1]
			}
		}
	}
	for _, wheel := range wheelURLs {
		w := strings.TrimSpace(wheel)
		if w == "" {
			continue
		}
		wheelName := filepath.Base(w)
		if u, err := url.Parse(w); err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
			wheelName = path.Base(u.Path)
		}
		if m := receiptWheelNameRE.FindStringSubmatch(wheelName); len(m) > 2 && matchesManagedFamilyDist(m[1], family) {
			return m[2]
		}
	}
	for _, pkg := range packages {
		if m := receiptPkgPinRE.FindStringSubmatch(pkg); len(m) > 2 && matchesManagedFamilyDist(m[1], family) {
			return m[2]
		}
	}
	if text := strings.TrimSpace(fallbackName); text != "" {
		for _, re := range []*regexp.Regexp{receiptPrismVerRE, receiptBuildVerRE, receiptSemverRE} {
			if m := re.FindStringSubmatch(text); len(m) > 1 {
				return m[1]
			}
		}
	}
	return ""
}

// ReadManagedEngineReceipt reads and validates .inferyard-managed-engine.json inside installDir.
func ReadManagedEngineReceipt(installDir string) map[string]any {
	target := filepath.Join(installDir, ManagedEngineReceiptName)
	info, err := os.Lstat(target)
	if err != nil || isLinkedInfo(info) || !info.Mode().IsRegular() || info.Size() > maxManagedReceiptBytes {
		return nil
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil || doc["definition"] != ManagedEngineDefinition {
		return nil
	}
	fam, _ := doc["family"].(string)
	mode, _ := doc["install_mode"].(string)
	if strings.TrimSpace(fam) == "" || strings.TrimSpace(mode) == "" {
		return nil
	}
	return doc
}

// WriteManagedEngineReceipt atomically writes a 0600 .inferyard-managed-engine.json receipt.
func WriteManagedEngineReceipt(installDir string, opts ManagedEngineReceiptOptions) (string, error) {
	family, installMode := strings.TrimSpace(opts.Family), strings.TrimSpace(opts.InstallMode)
	if family == "" || installMode == "" {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	if info, err := os.Lstat(installDir); err == nil && isLinkedInfo(info) {
		return "", NewPrepError("unsafe_output_path", 2, nil)
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return "", diskErr(err)
	}
	target := filepath.Join(installDir, ManagedEngineReceiptName)
	if info, err := os.Lstat(target); err == nil && isLinkedInfo(info) {
		return "", NewPrepError("unsafe_output_path", 2, nil)
	}
	installedAt := strings.TrimSpace(opts.InstalledAt)
	if installedAt == "" {
		installedAt = time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	}
	payload := map[string]any{
		"definition": ManagedEngineDefinition, "family": family,
		"version": strings.TrimSpace(opts.Version), "release_id": strings.TrimSpace(opts.ReleaseID),
		"build_id": strings.TrimSpace(opts.BuildID), "install_mode": installMode,
		"source_url": SanitizeReceiptSourceURL(opts.SourceURL), "installed_at": installedAt,
	}
	raw, err := marshalIndentedJSON(payload)
	if err != nil {
		return "", diskErr(err)
	}
	if err := atomicWriteFile(target, raw, "."+ManagedEngineReceiptName+"."); err != nil {
		return "", diskErr(err)
	}
	return target, nil
}

func findVenvDistInfos(venvDir, family string) []string {
	pkg := managedVenvFamilies[strings.ToLower(strings.TrimSpace(family))]
	if pkg == "" || !isRegularDir(venvDir) {
		return nil
	}
	var sites []string
	winSite := filepath.Join(venvDir, "Lib", "site-packages")
	if info, err := os.Stat(winSite); err == nil && info.IsDir() {
		sites = append(sites, winSite)
	}
	libDir := filepath.Join(venvDir, "lib")
	if entries, err := os.ReadDir(libDir); err == nil {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), "python") {
				site := filepath.Join(libDir, ent.Name(), "site-packages")
				if info, sErr := os.Stat(site); sErr == nil && info.IsDir() {
					sites = append(sites, site)
				}
			}
		}
	}
	pfxUnder, pfxDash := strings.ReplaceAll(pkg, "-", "_")+"-", pkg+"-"
	var found []string
	for _, site := range sites {
		entries, err := os.ReadDir(site)
		if err != nil {
			continue
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, ent := range entries {
			name := ent.Name()
			if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".dist-info") {
				continue
			}
			stem := strings.ToLower(strings.TrimSuffix(name, ".dist-info"))
			if strings.HasPrefix(stem, pfxUnder) || strings.HasPrefix(stem, pfxDash) {
				found = append(found, filepath.Join(site, name))
			}
		}
	}
	return found
}

func parseDistMetadataVersion(raw []byte) string {
	text := strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\r", "\n")
	var key string
	var val strings.Builder
	flush := func() (string, bool) {
		if strings.EqualFold(key, "version") {
			if v := strings.TrimSpace(val.String()); v != "" {
				return v, true
			}
		}
		return "", false
	}
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			break
		}
		if (line[0] == ' ' || line[0] == '\t') && key != "" {
			val.WriteByte('\n')
			val.WriteString(line)
			continue
		}
		if v, ok := flush(); ok {
			return v
		}
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			key = ""
			val.Reset()
			continue
		}
		key = strings.TrimSpace(k)
		val.Reset()
		val.WriteString(strings.TrimSpace(rest))
	}
	v, _ := flush()
	return v
}

func readVenvPackageVersion(venvDir, family string) string {
	for _, distInfo := range findVenvDistInfos(venvDir, family) {
		for _, name := range []string{"METADATA", "PKG-INFO"} {
			raw, err := os.ReadFile(filepath.Join(distInfo, name))
			if err != nil || len(raw) == 0 {
				continue
			}
			if ver := parseDistMetadataVersion(raw); ver != "" {
				return ver
			}
			break
		}
	}
	return ""
}
