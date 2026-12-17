package remotenode

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

var (
	modelOwnerRepoRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	winReservedNames = map[string]struct{}{
		"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
		"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
		"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
	}
	allowedDownloadSources = map[string]struct{}{
		"huggingface": {},
		"modelscope":  {},
		"github":      {},
		"":            {},
	}
)

type downloadPlan struct {
	destination         string
	keepPartial         bool
	preserveDestination bool
	cleanupOnly         bool
	replaceUnit         string
	managed             bool
}

func paramText(params map[string]any, key string) (string, *remote.RPCError) {
	raw, exists := params[key]
	if !exists {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok || strings.ContainsRune(s, 0) {
		return "", &remote.RPCError{Code: "invalid_params", Message: key + " must be a string"}
	}
	return s, nil
}

func usesManagedVenv(params map[string]any) bool {
	mode, _ := params["install_mode"].(string)
	trimmed := strings.TrimSpace(mode)
	if trimmed == "managed_venv" {
		return true
	}
	if trimmed != "" {
		return false
	}
	if list, ok := params["packages"].([]any); ok && len(list) > 0 {
		return true
	}
	if list, ok := params["wheel_urls"].([]any); ok && len(list) > 0 {
		return true
	}
	return false
}

func hasControlOrNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 33 || s[i] >= 127 {
			return true
		}
	}
	return false
}

func isValidProxyPort(portStr string) bool {
	if portStr == "" {
		return true
	}
	for i := 0; i < len(portStr); i++ {
		if portStr[i] < '0' || portStr[i] > '9' {
			return false
		}
	}
	p, err := strconv.Atoi(portStr)
	return err == nil && p >= 1 && p <= 65535
}

func isValidProxyURL(parsed *url.URL) bool {
	if parsed.User != nil || parsed.Host == "" || strings.HasSuffix(parsed.Host, ":") || strings.Contains(parsed.Host, "@") || parsed.Hostname() == "" {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return false
	}
	return isValidProxyPort(parsed.Port())
}

func validateProxyOrigin(raw any) *remote.RPCError {
	if raw == nil {
		return nil
	}
	s, ok := raw.(string)
	if !ok || s == "" || hasControlOrNonASCII(s) || strings.ContainsAny(s, "?#") {
		return &remote.RPCError{Code: "invalid_params", Message: "invalid_proxy_origin"}
	}
	parsed, err := url.Parse(s)
	if err != nil || !isValidProxyURL(parsed) {
		return &remote.RPCError{Code: "invalid_params", Message: "invalid_proxy_origin"}
	}
	return nil
}

func isValidHFEndpointURL(parsed *url.URL) bool {
	if parsed.User != nil || parsed.Host == "" || strings.HasSuffix(parsed.Host, ":") || strings.Contains(parsed.Host, "@") || parsed.Hostname() == "" {
		return false
	}
	if strings.ToLower(parsed.Scheme) != "https" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	return isValidProxyPort(parsed.Port())
}

func validateHFEndpoint(raw any) *remote.RPCError {
	if raw == nil {
		return nil
	}
	s, ok := raw.(string)
	if !ok || s == "" || hasControlOrNonASCII(s) || strings.ContainsAny(s, "?#") {
		return &remote.RPCError{Code: "invalid_params", Message: "invalid_hf_endpoint"}
	}
	parsed, err := url.Parse(s)
	if err != nil || !isValidHFEndpointURL(parsed) {
		return &remote.RPCError{Code: "invalid_params", Message: "invalid_hf_endpoint"}
	}
	return nil
}

func validateSafeOutputName(name string) *remote.RPCError {
	return validateSafeOutputNameForOS(name, runtime.GOOS)
}

func validateSafeOutputNameForOS(name, goos string) *remote.RPCError {
	if name == "" || name == "." || name == ".." || name != strings.TrimSpace(name) {
		return &remote.RPCError{Code: "invalid_params", Message: "invalid download output name"}
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if ch < 32 || strings.ContainsRune(`/\:<>|?*"`, rune(ch)) {
			return &remote.RPCError{Code: "invalid_params", Message: "invalid download output name"}
		}
	}
	if goos == "windows" {
		if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
			return &remote.RPCError{Code: "invalid_params", Message: "invalid download output name"}
		}
		stem := strings.ToUpper(strings.SplitN(strings.TrimRight(name, ". "), ".", 2)[0])
		if _, reserved := winReservedNames[stem]; reserved {
			return &remote.RPCError{Code: "invalid_params", Message: "invalid download output name"}
		}
	}
	return nil
}

func rewriteModelScopeRepoAPIURL(rawURL string) (string, bool, *remote.RPCError) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", false, &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
	}
	if strings.ToLower(parsed.Host) != "modelscope.cn" {
		return rawURL, false, nil
	}
	cleanPath := strings.TrimRight(parsed.Path, "/")
	if !strings.HasPrefix(cleanPath, "/api/v1/models/") || !strings.HasSuffix(cleanPath, "/repo") {
		return rawURL, false, nil
	}
	repo := strings.TrimSuffix(strings.TrimPrefix(cleanPath, "/api/v1/models/"), "/repo")
	q := parsed.Query()
	refs, files := q["Revision"], q["FilePath"]
	if parsed.Scheme != "https" || parsed.Fragment != "" || len(q) != 2 || len(refs) != 1 || len(files) != 1 {
		return "", false, &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
	}
	escapedRef := url.PathEscape(refs[0])
	escapedFile := escapeURLPath(files[0])
	return "https://modelscope.cn/" + repo + "/blob/" + escapedRef + "/" + escapedFile, true, nil
}

func escapeURLPath(p string) string {
	parts := strings.Split(p, "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return strings.Join(parts, "/")
}

func allowedHFEndpointHost(hfEndpoint string) string {
	if hfEndpoint == "" || hasControlOrNonASCII(hfEndpoint) || strings.ContainsAny(hfEndpoint, "?#") {
		return ""
	}
	parsed, err := url.Parse(hfEndpoint)
	if err != nil || !isValidHFEndpointURL(parsed) {
		return ""
	}
	return strings.ToLower(parsed.Host)
}

func isAllowedModelSourceHost(host, hfEndpoint string) bool {
	switch host {
	case "huggingface.co", provisioning.HFMirrorHost, "modelscope.cn":
		return true
	}
	allowed := allowedHFEndpointHost(hfEndpoint)
	return allowed != "" && host == allowed
}

func validateModelSourceOrigin(trimmed, hfEndpoint string) (string, *url.URL, *remote.RPCError) {
	if trimmed == "" || hasControlOrNonASCII(trimmed) || strings.Contains(trimmed, "#") {
		return "", nil, &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		return "", nil, &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
	}
	host := strings.ToLower(parsed.Host)
	if !isAllowedModelSourceHost(host, hfEndpoint) {
		return "", nil, &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
	}
	if strings.Contains(trimmed, "?") && parsed.RawQuery != "download=true" && parsed.RawQuery != "download=1" {
		return "", nil, &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
	}
	return host, parsed, nil
}

func parseModelSourceDefaultName(rawURL, hfEndpoint string) (string, *remote.RPCError) {
	rewritten, _, rpcErr := rewriteModelScopeRepoAPIURL(rawURL)
	if rpcErr != nil {
		return "", rpcErr
	}
	host, parsed, rpcErr := validateModelSourceOrigin(strings.TrimRight(rewritten, "/"), hfEndpoint)
	if rpcErr != nil {
		return "", rpcErr
	}
	segs, ok := decodeURLPathSegments(parsed.EscapedPath())
	if !ok || len(segs) < 2 {
		return "", &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
	}
	return extractModelDefaultName(host, segs)
}

func decodeURLPathSegments(escapedPath string) ([]string, bool) {
	rawParts := strings.Split(escapedPath, "/")
	out := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		if part == "" {
			continue
		}
		decoded, err := url.PathUnescape(part)
		if err != nil || decoded == "" || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, `/\`) || strings.ContainsRune(decoded, 0) {
			return nil, false
		}
		out = append(out, decoded)
	}
	return out, true
}

func isModelScopeRepoSummaryTail(isMSModels bool, tail []string) bool {
	return isMSModels && len(tail) == 1 && (tail[0] == "files" || tail[0] == "summary")
}

func isValidModelRef(ref string) bool {
	if ref == "" || strings.Contains(ref, "..") || hasControlOrNonASCII(ref) || strings.ContainsAny(ref, `/\:`) {
		return false
	}
	return true
}

func isValidModelAssetFileName(name string) bool {
	for _, ext := range []string{".gguf", ".ninfer"} {
		if strings.HasSuffix(name, ext) && len(name) > len(ext) {
			return true
		}
	}
	return false
}

func extractModelFileViewParts(isMSModels bool, tail []string) (string, []string, bool) {
	if len(tail) >= 3 && (tail[0] == "blob" || tail[0] == "resolve") {
		return tail[1], tail[2:], true
	}
	if isMSModels && len(tail) >= 4 && tail[0] == "file" && tail[1] == "view" {
		return tail[2], tail[3:], true
	}
	return "", nil, false
}

func modelTailDefaultName(repo string, isMSModels bool, tail []string) (string, *remote.RPCError) {
	if len(tail) == 0 || isModelScopeRepoSummaryTail(isMSModels, tail) {
		return repo, nil
	}
	if len(tail) >= 2 && tail[0] == "tree" {
		if !isValidModelRef(tail[1]) {
			return "", &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
		}
		if len(tail) > 2 {
			return tail[len(tail)-1], nil
		}
		return repo, nil
	}
	if ref, subParts, ok := extractModelFileViewParts(isMSModels, tail); ok {
		last := subParts[len(subParts)-1]
		if !isValidModelRef(ref) || !isValidModelAssetFileName(last) {
			return "", &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
		}
		return strings.TrimSuffix(last, ".gguf"), nil
	}
	return "", &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
}

func extractModelDefaultName(host string, segs []string) (string, *remote.RPCError) {
	isMSModels := host == "modelscope.cn" && segs[0] == "models"
	ownerIdx := 0
	if isMSModels {
		ownerIdx = 1
	}
	if len(segs) < ownerIdx+2 {
		return "", &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
	}
	owner, repo := segs[ownerIdx], segs[ownerIdx+1]
	if !modelOwnerRepoRE.MatchString(owner) || !modelOwnerRepoRE.MatchString(repo) {
		return "", &remote.RPCError{Code: "invalid_params", Message: "invalid_model_source"}
	}
	return modelTailDefaultName(repo, isMSModels, segs[ownerIdx+2:])
}

func computeEngineDest(workspace string, params map[string]any) (string, *remote.RPCError) {
	family, _ := params["family"].(string)
	releaseID, _ := params["release_id"].(string)
	if !validServiceID(family) || !validServiceID(releaseID) {
		return "", &remote.RPCError{Code: "invalid_params", Message: "invalid engine family or release_id"}
	}
	name := family + "-" + releaseID
	if rawOut, ok := params["out_name"].(string); ok && strings.TrimSpace(rawOut) != "" {
		cleaned := strings.TrimSpace(rawOut)
		if cleaned == "." || cleaned == ".." || !validServiceID(cleaned) {
			return "", &remote.RPCError{Code: "invalid_params", Message: "invalid engine out_name"}
		}
		name = cleaned
	}
	if rpcErr := validateSafeOutputName(name); rpcErr != nil {
		return "", rpcErr
	}
	return filepath.Join(workspace, "engines", name), nil
}

func checkNoDownloadSymlinks(workspace, destination string) *remote.RPCError {
	for _, dir := range []string{workspace, filepath.Dir(destination), destination} {
		if isSymlinkPath(dir) {
			return &remote.RPCError{Code: "invalid_params", Message: "download output cannot be a symlink"}
		}
	}
	return nil
}

func resolveManagedEngineUnit(rawPath, workspace string) (string, *remote.RPCError) {
	if strings.TrimSpace(rawPath) == "" || strings.ContainsRune(rawPath, 0) {
		return "", nil
	}
	if isSymlinkPath(workspace) {
		return "", &remote.RPCError{Code: "invalid_params", Message: "asset_delete_symlink_refused"}
	}
	target := filepath.Clean(rawPath)
	ws := filepath.Clean(workspace)
	if !isPathStrictlyWithin(target, ws) {
		ws = resolvePathLikePython(ws)
	}
	if !isPathStrictlyWithin(target, ws) || hasParentTraversalSegment(rawPath) {
		return "", nil
	}
	if rpcErr := checkNoSymlinkAncestors(rawPath, ws, "asset_delete_symlink_refused"); rpcErr != nil {
		return "", rpcErr
	}
	unit := managedDeleteUnit(target, ws)
	resolved, err := filepath.EvalSymlinks(unit)
	if err != nil {
		return "", nil
	}
	enginesRoot := resolvePathLikePython(filepath.Join(ws, "engines"))
	if filepath.Dir(resolved) != enginesRoot || !isExistingDir(resolved) {
		return "", nil
	}
	return resolved, nil
}

func validateManagedVenvPython(unitReal, venvDir string) *remote.RPCError {
	venvPy := filepath.Join(venvDir, "bin", "python3")
	if runtime.GOOS == "windows" {
		venvPy = filepath.Join(venvDir, "Scripts", "python.exe")
	}
	info, statErr := os.Stat(venvPy)
	if statErr != nil || info.IsDir() {
		return &remote.RPCError{Code: "invalid_params", Message: "managed_venv python is missing or outside engine directory"}
	}
	parentReal, err := filepath.EvalSymlinks(filepath.Dir(venvPy))
	if err != nil || (parentReal != unitReal && !isPathStrictlyWithin(parentReal, unitReal)) {
		return &remote.RPCError{Code: "invalid_params", Message: "managed_venv python is missing or outside engine directory"}
	}
	return nil
}

func validateManagedVenvTarget(unitDir, expectedFamily string) *remote.RPCError {
	if expectedFamily == "" {
		return &remote.RPCError{Code: "invalid_params", Message: "family is required for managed_venv upgrade"}
	}
	if isSymlinkPath(unitDir) || !isExistingDir(unitDir) {
		return &remote.RPCError{Code: "invalid_params", Message: "managed_venv directory is missing or symlinked"}
	}
	doc, err := readExistingJSONMap(filepath.Join(unitDir, "installation.json"))
	if err != nil || doc == nil {
		return &remote.RPCError{Code: "invalid_params", Message: "managed_venv installation.json not found or invalid"}
	}
	if fam, _ := doc["family"].(string); strings.TrimSpace(fam) != expectedFamily {
		return &remote.RPCError{Code: "invalid_params", Message: "managed_venv family mismatch"}
	}
	venvDir := filepath.Join(unitDir, "venv")
	unitReal, evalErr := filepath.EvalSymlinks(unitDir)
	if isSymlinkPath(venvDir) || !isExistingDir(venvDir) || evalErr != nil {
		return &remote.RPCError{Code: "invalid_params", Message: "managed_venv directory is missing or symlinked"}
	}
	return validateManagedVenvPython(unitReal, venvDir)
}

func replaceTargetWorkspace(rawPath string, workspaces []string) string {
	if valid, ok := validAbsolutePath(rawPath); ok {
		if owner := owningWorkspace(valid, workspaces); owner != "" {
			return owner
		}
	}
	return workspaces[0]
}

func isResumableEngineDir(dir string, params map[string]any) bool {
	allowed := resolveEnginePartNames(params)
	if len(allowed) == 0 {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || isSymlinkPath(filepath.Join(dir, ent.Name())) {
			return false
		}
		if _, ok := allowed[ent.Name()]; !ok {
			return false
		}
	}
	return true
}
