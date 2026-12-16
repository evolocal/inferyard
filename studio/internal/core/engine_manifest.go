package core

import (
	"cmp"
	"encoding/json"
	"inferyard/studio/internal/core/version"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const (
	enginesManifestDefinition = "inferyard-engines-manifest.v1"
	enginesManifestFilename   = "engines.manifest.json"
	maxEngineManifestBytes    = 4 << 20
)

type enginesManifestFile struct {
	Definition string                          `json:"definition"`
	UpdatedAt  string                          `json:"updated_at"`
	Engines    map[string]managedEngineReceipt `json:"engines"`
}

var engineManifestMu sync.Mutex

func sanitizeReceiptSourceURL(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	u, err := url.Parse(text)
	if err != nil {
		return text
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return text
	}
	u.User = nil
	u.ForceQuery = false
	u.RawQuery = ""
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}

func engineManifestPathAndKey(engineDir string) (string, string, bool) {
	trimmed := strings.TrimSpace(engineDir)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", "", false
	}
	clean := filepath.Clean(trimmed)
	parent, key := filepath.Dir(clean), filepath.Base(clean)
	if parent == "" || parent == clean || key == "" || key == "." || key == ".." || key == string(filepath.Separator) {
		return "", "", false
	}
	return filepath.Join(parent, enginesManifestFilename), key, true
}

func isValidManagedReceipt(r managedEngineReceipt) bool {
	return r.Definition == managedEngineDefinition &&
		strings.TrimSpace(r.Family) != "" &&
		strings.TrimSpace(r.InstallMode) != ""
}

func sanitizeManagedReceiptForWrite(r managedEngineReceipt) (managedEngineReceipt, error) {
	r.Definition = cmp.Or(strings.TrimSpace(r.Definition), managedEngineDefinition)
	r.Family = strings.TrimSpace(r.Family)
	r.Version = strings.TrimSpace(r.Version)
	r.ReleaseID = strings.TrimSpace(r.ReleaseID)
	r.BuildID = strings.TrimSpace(r.BuildID)
	r.InstallMode = strings.TrimSpace(r.InstallMode)
	r.SourceURL = sanitizeReceiptSourceURL(r.SourceURL)
	r.InstalledAt = strings.TrimSpace(r.InstalledAt)
	if !isValidManagedReceipt(r) {
		return managedEngineReceipt{}, os.ErrInvalid
	}
	return r, nil
}

func managedReceiptHasMissingFields(r managedEngineReceipt) bool {
	return r.Version == "" || r.ReleaseID == "" || r.BuildID == "" || r.SourceURL == "" || r.InstalledAt == ""
}

func mergeManagedReceiptMissing(primary, fallback managedEngineReceipt) managedEngineReceipt {
	primary.Family = cmp.Or(primary.Family, fallback.Family)
	primary.Version = cmp.Or(primary.Version, fallback.Version)
	primary.ReleaseID = cmp.Or(primary.ReleaseID, fallback.ReleaseID)
	primary.BuildID = cmp.Or(primary.BuildID, fallback.BuildID)
	primary.InstallMode = cmp.Or(primary.InstallMode, fallback.InstallMode)
	primary.SourceURL = cmp.Or(primary.SourceURL, fallback.SourceURL)
	primary.InstalledAt = cmp.Or(primary.InstalledAt, fallback.InstalledAt)
	return primary
}

func readRegularBoundedFile(path string, maxBytes int64) ([]byte, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxBytes {
		return nil, false
	}
	raw, err := os.ReadFile(path)
	if err != nil || int64(len(raw)) > maxBytes {
		return nil, false
	}
	return raw, true
}

func loadEngineManifestLocked(manifestPath string) (enginesManifestFile, bool, error) {
	empty := enginesManifestFile{
		Definition: enginesManifestDefinition,
		Engines:    map[string]managedEngineReceipt{},
	}
	info, err := os.Lstat(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return empty, false, nil
		}
		return empty, false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxEngineManifestBytes {
		return empty, false, os.ErrInvalid
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return empty, false, err
	}
	var doc enginesManifestFile
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Definition != enginesManifestDefinition {
		return empty, false, os.ErrInvalid
	}
	if doc.Engines == nil {
		doc.Engines = map[string]managedEngineReceipt{}
	}
	return doc, true, nil
}

func saveEngineManifestLocked(manifestPath string, doc enginesManifestFile) error {
	if isSymlinkPath(manifestPath) {
		return os.ErrInvalid
	}
	doc.Definition = enginesManifestDefinition
	doc.UpdatedAt = now()
	if doc.Engines == nil {
		doc.Engines = map[string]managedEngineReceipt{}
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(manifestPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(dir, manifestPath, append(raw, '\n'), 0o600)
}

func readEngineManifestEntry(engineDir string) (managedEngineReceipt, bool) {
	return readEngineManifestEntryCached(engineDir)
}

func upsertEngineManifestEntry(engineDir string, receipt managedEngineReceipt) error {
	manifestPath, key, ok := engineManifestPathAndKey(engineDir)
	if !ok || isSymlinkPath(engineDir) {
		return os.ErrInvalid
	}
	clean, err := sanitizeManagedReceiptForWrite(receipt)
	if err != nil {
		return err
	}
	engineManifestMu.Lock()
	defer engineManifestMu.Unlock()
	doc, _, err := loadEngineManifestLocked(manifestPath)
	if err != nil {
		return err
	}
	doc.Engines[key] = clean
	if err := saveEngineManifestLocked(manifestPath, doc); err != nil {
		evictManifestCache(manifestPath)
		return err
	}
	storeManifestCache(manifestPath, doc)
	return nil
}

func removeEngineManifestEntry(engineDir string) error {
	manifestPath, key, ok := engineManifestPathAndKey(engineDir)
	if !ok {
		return nil
	}
	engineManifestMu.Lock()
	defer engineManifestMu.Unlock()
	doc, exists, err := loadEngineManifestLocked(manifestPath)
	if !exists || err != nil {
		evictManifestCache(manifestPath)
		return err
	}
	if _, present := doc.Engines[key]; !present {
		return nil
	}
	delete(doc.Engines, key)
	if err := saveEngineManifestLocked(manifestPath, doc); err != nil {
		evictManifestCache(manifestPath)
		return err
	}
	storeManifestCache(manifestPath, doc)
	return nil
}

func readLegacyEngineFallback(engineDir string) (managedEngineReceipt, bool) {
	if receipt, ok := readLegacyManagedReceiptFile(engineDir); ok {
		return receipt, true
	}
	if receipt, ok := readLegacyEnginePrepareReceipt(engineDir); ok {
		return receipt, true
	}
	if receipt, ok := readLegacyRuntimeReceipt(engineDir); ok {
		return receipt, true
	}
	return readLegacyInstallationReceipt(engineDir)
}

func readLegacyManagedReceiptFile(engineDir string) (managedEngineReceipt, bool) {
	raw, ok := readRegularBoundedFile(filepath.Join(engineDir, managedEngineReceiptName), maxInstallationBytes)
	if !ok {
		return managedEngineReceipt{}, false
	}
	var receipt managedEngineReceipt
	if json.Unmarshal(raw, &receipt) != nil || !isValidManagedReceipt(receipt) {
		return managedEngineReceipt{}, false
	}
	receipt.SourceURL = sanitizeReceiptSourceURL(receipt.SourceURL)
	return receipt, true
}

func inferLegacyEngineFamily(explicit, binaryRef, sourceURL string) string {
	if fam := strings.TrimSpace(explicit); fam != "" {
		return fam
	}
	bin := strings.ToLower(filepath.Base(strings.ReplaceAll(strings.TrimSpace(binaryRef), "\\", "/")))
	switch {
	case strings.HasPrefix(bin, "llama-server"):
		return "llama-cpp"
	case strings.HasPrefix(bin, "ninfer-"):
		return "ninfer"
	}
	if strings.Contains(strings.ToLower(sourceURL), "kvmem/kvmem") {
		return "ninfer"
	}
	return "llama-cpp"
}

func readLegacyEnginePrepareReceipt(engineDir string) (managedEngineReceipt, bool) {
	raw, ok := readRegularBoundedFile(filepath.Join(engineDir, "engine-prepare.json"), maxInstallationBytes)
	if !ok {
		return managedEngineReceipt{}, false
	}
	var doc struct {
		Family      string `json:"family"`
		Version     string `json:"version"`
		SourceURL   string `json:"source_url"`
		Engine      string `json:"engine"`
		Out         string `json:"out"`
		RetrievedAt string `json:"retrieved_at"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return managedEngineReceipt{}, false
	}
	if cmp.Or(strings.TrimSpace(doc.Family), strings.TrimSpace(doc.Version), strings.TrimSpace(doc.SourceURL), strings.TrimSpace(doc.Engine), strings.TrimSpace(doc.Out)) == "" {
		return managedEngineReceipt{}, false
	}
	sourceURL := sanitizeReceiptSourceURL(doc.SourceURL)
	ver := strings.TrimSpace(doc.Version)
	if ver == "" && sourceURL != "" {
		ver = cmp.Or(version.ExtractTagFromReleaseURL(sourceURL), version.ExtractRawTagFromReleaseURL(sourceURL))
	}
	return managedEngineReceipt{
		Definition:  managedEngineDefinition,
		Family:      inferLegacyEngineFamily(doc.Family, doc.Engine, sourceURL),
		Version:     ver,
		InstallMode: "binary",
		SourceURL:   sourceURL,
		InstalledAt: strings.TrimSpace(doc.RetrievedAt),
	}, true
}

func readLegacyRuntimeReceipt(engineDir string) (managedEngineReceipt, bool) {
	raw, ok := readRegularBoundedFile(filepath.Join(engineDir, "runtime-receipt.json"), maxInstallationBytes)
	if !ok {
		return managedEngineReceipt{}, false
	}
	var doc struct {
		Kind          string `json:"kind"`
		Family        string `json:"family"`
		EngineRelease string `json:"engine_release"`
		Version       string `json:"version"`
		EngineBinary  string `json:"engine_binary"`
		Engine        string `json:"engine"`
		Mode          string `json:"mode"`
		InstallMode   string `json:"install_mode"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return managedEngineReceipt{}, false
	}
	if cmp.Or(strings.TrimSpace(doc.Kind), strings.TrimSpace(doc.Family), strings.TrimSpace(doc.EngineRelease), strings.TrimSpace(doc.Version), strings.TrimSpace(doc.EngineBinary), strings.TrimSpace(doc.Engine), strings.TrimSpace(doc.Mode)) == "" {
		return managedEngineReceipt{}, false
	}
	return managedEngineReceipt{
		Definition:  managedEngineDefinition,
		Family:      inferLegacyEngineFamily(doc.Family, cmp.Or(doc.EngineBinary, doc.Engine), ""),
		Version:     cmp.Or(strings.TrimSpace(doc.EngineRelease), strings.TrimSpace(doc.Version)),
		InstallMode: cmp.Or(strings.TrimSpace(doc.InstallMode), "binary"),
	}, true
}

func readLegacyInstallationReceipt(engineDir string) (managedEngineReceipt, bool) {
	instPath := filepath.Join(engineDir, "installation.json")
	decl, ok := readInstallationDecl(instPath)
	if !ok {
		return managedEngineReceipt{}, false
	}
	family := strings.TrimSpace(decl.Family)
	if family == "" || !slices.Contains(validLocalEngineFamilies, family) {
		return managedEngineReceipt{}, false
	}
	if family == "strata" {
		r, ok := readStrataRuntimeReceipt(engineDir)
		if !ok {
			return managedEngineReceipt{}, false
		}
		return managedEngineReceipt{
			Definition:  managedEngineDefinition,
			Family:      "strata",
			Version:     cmp.Or(strings.TrimSpace(r.ReleaseVersion), strings.TrimSpace(decl.Version)),
			InstallMode: ManagedStrataInstallMode,
			SourceURL:   sanitizeReceiptSourceURL(r.Source),
		}, true
	}
	if family == "polystrata" {
		if !hasPolystrataRuntimeReceipt(engineDir) {
			return managedEngineReceipt{}, false
		}
		return managedEngineReceipt{
			Definition:  managedEngineDefinition,
			Family:      "polystrata",
			Version:     readInstallationVersion(instPath),
			InstallMode: "polystrata",
		}, true
	}
	if !isSelfContainedEngineInstallation(engineDir, instPath) {
		return managedEngineReceipt{}, false
	}
	mode := "binary"
	ver := strings.TrimSpace(decl.Version)
	if family == "vllm" || family == "mlx-lm" || family == "omlx" {
		mode = managedEngineVenvInstallMode
		if ver == "" {
			ver = readVenvPackageVersion(registryEntry{path: instPath, installation: instPath, family: family}, family)
		}
	}
	return managedEngineReceipt{
		Definition:  managedEngineDefinition,
		Family:      family,
		Version:     ver,
		InstallMode: mode,
	}, true
}
