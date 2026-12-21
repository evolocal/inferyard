package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func hasIssueCode(issues []doctorIssue, code string) bool {
	return slices.ContainsFunc(issues, func(it doctorIssue) bool { return it.Code == code })
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newUpdateFixtureServer(t *testing.T, ver string, payload []byte, sumsOverride string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var reqs atomic.Int32
	asset := cliReleaseAssetName(ver, runtime.GOOS, runtime.GOARCH)
	sums := pick(sumsOverride != "", sumsOverride, fmt.Sprintf("%s  %s\n", sha256Hex(payload), asset))
	var base string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		switch r.URL.Path {
		case "/latest.json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(updateManifest{TagName: "v" + ver, Name: "v" + ver, HTMLURL: base + "/releases/tag/v" + ver, Assets: []updateReleaseAsset{{Name: "SHA256SUMS", BrowserDownloadURL: base + "/SHA256SUMS", Size: int64(len(sums))}, {Name: asset, BrowserDownloadURL: base + "/" + asset, Size: int64(len(payload))}}})
		case "/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		case "/" + asset:
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	base = "http://" + srv.Listener.Addr().String()
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &reqs
}

func TestDetectInstallOwnershipMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, resolved, goos, ver, src, want string
		existing                             []string
	}{
		{"macos app macos", "/Applications/InferYard Studio.app/Contents/MacOS/inferyard", "darwin", "0.0.60", "", installOwnershipStudio, nil},
		{"macos app resources", "/Users/a/Applications/InferYard Studio.app/Contents/Resources/bin/inferyard", "darwin", "0.0.60", "", installOwnershipStudio, nil},
		{"linux studio sibling", "/opt/studio/inferyard", "linux", "0.0.60", "", installOwnershipStudio, []string{"/opt/studio/inferyard-studio"}},
		{"windows studio bin parent", `C:\Users\a\AppData\Local\Programs\InferYard Studio\bin\inferyard.exe`, "windows", "0.0.60", "", installOwnershipStudio, []string{`C:\Users\a\AppData\Local\Programs\InferYard Studio\inferyard-studio.exe`}},
		{"windows standalone", `C:\Users\a\AppData\Local\inferyard\bin\inferyard.exe`, "windows", "0.0.60", "", installOwnershipStandalone, nil},
		{"dev version", "/usr/local/bin/inferyard", "darwin", "dev", "", installOwnershipDev, nil},
		{"go build cache", "/var/folders/xx/T/go-build123/b001/exe/inferyard", "darwin", "0.0.60", "", installOwnershipDev, nil},
		{"repo build dir", "/src/inferyard/studio/build/inferyard", "darwin", "0.0.60", "", installOwnershipDev, []string{"/src/inferyard/go.mod"}},
		{"standalone local bin", "/Users/a/.local/bin/inferyard", "darwin", "0.0.60", "", installOwnershipStandalone, nil},
	} {
		got := detectInstallOwnership(tc.resolved, tc.goos, tc.ver, tc.src, func(p string) bool { return slices.Contains(tc.existing, p) })
		want(t, got == tc.want, "%s: got %q, want %q", tc.name, got, tc.want)
	}
}

func TestDoctorScanAndSubprocess(t *testing.T) {
	tmp, exe, sep := t.TempDir(), cliBinaryNameForOS(runtime.GOOS), string(os.PathListSeparator)
	mkFake := func(p string) string {
		writeTestFile(t, p, []byte("#!/bin/sh\nexit 0\n"), 0o755)
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Clean(r)
		}
		return filepath.Clean(p)
	}
	bin1, bin2, studioDir := filepath.Join(tmp, "b1"), filepath.Join(tmp, "b2"), filepath.Join(tmp, "studio")
	cli1, cli2, studioCLI := filepath.Join(bin1, exe), filepath.Join(bin2, exe), filepath.Join(studioDir, exe)
	res1, res2, resStudio := mkFake(cli1), mkFake(cli2), mkFake(studioCLI)
	mkFake(filepath.Join(studioDir, pick(runtime.GOOS == "windows", "inferyard-studio.exe", "inferyard-studio")))
	scan := func(c doctorScanConfig) doctorReport {
		c.GOOS, c.IgnoreSystemStudio = runtime.GOOS, true
		return runDoctorScan(context.Background(), c)
	}
	var probes atomic.Int32
	healthy := scan(doctorScanConfig{PathEnv: bin1 + sep + bin1, ActiveInfo: installInfo{cli1, res1, installOwnershipStandalone}, ActiveVersion: "0.0.60", Probe: func(context.Context, string) (doctorProbeResult, error) {
		probes.Add(1)
		return doctorProbeResult{}, nil
	}})
	want(t, healthy.Status == doctorStatusOK && probes.Load() == 0 && len(healthy.PathEntries) == 1, "healthy: %+v", healthy)
	probeMap := map[string]doctorProbeResult{canonicalCompareKey(res2, runtime.GOOS): {"0.0.58", installOwnershipStandalone}, canonicalCompareKey(resStudio, runtime.GOOS): {"0.0.60", installOwnershipStudio}}
	conflict := scan(doctorScanConfig{PathEnv: bin1 + sep + bin2, ActiveInfo: installInfo{cli1, res1, installOwnershipStandalone}, ActiveVersion: "0.0.55", ExtraStudioPaths: []string{studioCLI}, Probe: func(_ context.Context, target string) (doctorProbeResult, error) {
		if r, ok := probeMap[canonicalCompareKey(target, runtime.GOOS)]; ok {
			return r, nil
		}
		return doctorProbeResult{"0.0.55", installOwnershipStandalone}, nil
	}})
	var txt bytes.Buffer
	writeDoctorTextReport(&txt, conflict)
	want(t, conflict.Status == doctorStatusConflict && len(conflict.Remediations) > 0 && strings.Contains(txt.String(), "CONFLICT") && strings.Contains(txt.String(), "Recommended actions:") && hasIssueCode(conflict.Issues, "standalone_shadows_studio") && hasIssueCode(conflict.Issues, "path_shadowing") && hasIssueCode(conflict.Issues, "version_mismatch"), "conflict: %+v\n%s", conflict, txt.String())
	if runtime.GOOS != "windows" {
		linkDir, dangDir := filepath.Join(tmp, "links"), filepath.Join(tmp, "dangling")
		noErr(t, os.MkdirAll(linkDir, 0o755))
		noErr(t, os.MkdirAll(dangDir, 0o755))
		studioLink := filepath.Join(linkDir, "inferyard")
		noErr(t, os.Symlink(studioCLI, studioLink))
		sRep := scan(doctorScanConfig{PathEnv: linkDir, ActiveInfo: installInfo{studioLink, resStudio, installOwnershipStudio}, ActiveVersion: "0.0.60", ExtraStudioPaths: []string{studioCLI}})
		want(t, sRep.Status == doctorStatusOK && len(sRep.StudioInstallations) == 1, "studio symlink: %+v", sRep)
		noErr(t, os.Symlink(filepath.Join(tmp, "missing", "inferyard"), filepath.Join(dangDir, "inferyard")))
		dRep := scan(doctorScanConfig{PathEnv: dangDir, ActiveInfo: installInfo{cli1, res1, installOwnershipStandalone}, ActiveVersion: "0.0.60"})
		want(t, dRep.Status == doctorStatusConflict && hasIssueCode(dRep.Issues, "dangling_symlink"), "dangling: %+v", dRep)
	}
	if testing.Short() {
		return
	}
	rawBin := must(os.ReadFile(sharedInferyardBin(t)))(t)
	sb1, sb2 := filepath.Join(tmp, "sb1"), filepath.Join(tmp, "sb2")
	scli1 := filepath.Join(sb1, exe)
	writeTestFile(t, scli1, rawBin, 0o755)
	c, o, _ := runCLICmd(t, scli1, nil, "--version")
	want(t, c == 0 && strings.Contains(o, "source=standalone"), "--version: %d %q", c, o)
	baseEnv := []string{"INFERYARD_IGNORE_SYSTEM_STUDIO=1", "INFERYARD_STUDIO_CLI="}
	c, o, _ = runCLICmd(t, scli1, append(baseEnv, "PATH="+sb1), "doctor", "--json")
	want(t, c == exitOK && strings.Contains(o, `"status":"ok"`), "healthy doctor: %d %s", c, o)
	writeTestFile(t, filepath.Join(sb2, exe), rawBin, 0o755)
	c, o, _ = runCLICmd(t, scli1, append(baseEnv, "PATH="+sb1+sep+sb2), "doctor", "--json")
	var rep doctorReport
	want(t, json.Unmarshal([]byte(strings.TrimSpace(o)), &rep) == nil && c == exitIncomplete && hasIssueCode(rep.Issues, "path_shadowing"), "conflict doctor: %d %+v", c, rep)
}

func TestUpdateOwnershipReplaceFallbackAndCLI(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	writeTestFile(t, target, []byte("old-v0.0.60"), 0o755)
	info := installInfo{target, target, installOwnershipStandalone}
	execUp := func(o updateOptions) (updateResult, int) { return executeUpdate(context.Background(), o) }
	srv99, reqs := newUpdateFixtureServer(t, "0.0.99", []byte("new"), "")
	for owner, exp := range map[string]string{installOwnershipStudio: "managed_by_studio", installOwnershipDev: "managed_by_dev"} {
		r, c := execUp(updateOptions{ManifestURL: srv99.URL + "/latest.json", CurrentVersion: "0.0.60", HTTPClient: srv99.Client(), Info: installInfo{target, target, owner}})
		want(t, c == exitBlocked && r.Status == exp && !r.CanSelfUpdate && reqs.Load() == 0, "owner=%s: %d %+v", owner, c, r)
	}
	r, c := execUp(updateOptions{Check: true, ManifestURL: srv99.URL + "/latest.json", CurrentVersion: "0.0.60", HTTPClient: srv99.Client(), Info: installInfo{target, target, installOwnershipStudio}})
	want(t, c == exitOK && r.UpdateAvailable && r.TargetVersion == "0.0.99" && !r.CanSelfUpdate, "studio --check: %d %+v", c, r)
	srvSame, _ := newUpdateFixtureServer(t, "0.0.60", []byte("bin-60"), "")
	r, c = execUp(updateOptions{ManifestURL: srvSame.URL + "/latest.json", CurrentVersion: "0.0.60", Info: info, HTTPClient: srvSame.Client()})
	want(t, c == exitOK && r.Status == "up_to_date", "up_to_date: %d %+v", c, r)
	r, c = execUp(updateOptions{Check: true, ManifestURL: srvSame.URL + "/latest.json", CurrentVersion: "0.0.60-rc.1", Info: info, HTTPClient: srvSame.Client()})
	want(t, c == exitOK && r.UpdateAvailable, "prerelease: %d %+v", c, r)
	srvBad, _ := newUpdateFixtureServer(t, "0.0.61", []byte("bad"), strings.Repeat("a", 64)+"  "+cliReleaseAssetName("0.0.61", runtime.GOOS, runtime.GOARCH)+"\n")
	r, c = execUp(updateOptions{ManifestURL: srvBad.URL + "/latest.json", CurrentVersion: "0.0.60", Info: info, HTTPClient: srvBad.Client()})
	want(t, c == exitError && strings.Contains(strings.ToLower(r.Error), "checksum mismatch") && string(must(os.ReadFile(target))(t)) == "old-v0.0.60", "checksum: %d %+v", c, r)
	newPayload := []byte("#!/bin/sh\necho 0.0.61\n")
	srvNew, _ := newUpdateFixtureServer(t, "0.0.61", newPayload, "")
	r, c = execUp(updateOptions{ManifestURL: srvNew.URL + "/latest.json", CurrentVersion: "0.0.60", Info: info, HTTPClient: srvNew.Client()})
	want(t, c == exitOK && r.Status == "updated" && r.SHA256 == sha256Hex(newPayload) && len(must(os.ReadDir(tmp))(t)) == 1, "update: %d %+v", c, r)
	srvDown, _ := newUpdateFixtureServer(t, "0.0.59", []byte("#!/bin/sh\necho 0.0.59\n"), "")
	r, c = execUp(updateOptions{TargetVersion: "v0.0.59", DownloadBase: srvDown.URL, CurrentVersion: "0.0.61", Info: info, HTTPClient: srvDown.Client()})
	want(t, c == exitOK && r.Status == "updated" && r.TargetVersion == "0.0.59", "downgrade: %d %+v", c, r)
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer errSrv.Close()
	fbSrv, _ := newUpdateFixtureServer(t, "0.0.62", []byte("bin-62"), "")
	r, c = execUp(updateOptions{Check: true, ManifestURL: errSrv.URL + "/latest.json", FallbackURL: fbSrv.URL + "/latest.json", CurrentVersion: "0.0.60", Info: info, HTTPClient: fbSrv.Client()})
	want(t, c == exitOK && r.TargetVersion == "0.0.62", "manifest fallback: %d %+v", c, r)
	const ver = "0.0.70"
	asset, payload := cliReleaseAssetName(ver, "linux", "amd64"), []byte("fallback-linux-bin")
	manB, _ := json.Marshal(updateManifest{TagName: "v" + ver, Assets: []updateReleaseAsset{{Name: "SHA256SUMS", BrowserDownloadURL: defaultUpdateR2DownloadBase + "/v" + ver + "/SHA256SUMS"}, {Name: asset, BrowserDownloadURL: defaultUpdateR2DownloadBase + "/v" + ver + "/" + asset}}})
	routes := map[string]string{defaultUpdateManifestURL: string(manB), defaultUpdateR2DownloadBase + "/v" + ver + "/SHA256SUMS": fmt.Sprintf("%s  %s\n", sha256Hex(payload), asset), defaultUpdateDownloadURL + "/v" + ver + "/" + asset: string(payload)}
	var applied []byte
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, ok := routes[r.URL.String()]
		code := pick(ok, 200, pick(r.URL.String() == defaultUpdateR2DownloadBase+"/v"+ver+"/"+asset, 503, 404))
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewBufferString(body)), Header: http.Header{}, Request: r}, nil
	})
	r, c = execUp(updateOptions{GOOS: "linux", GOARCH: "amd64", CurrentVersion: "0.0.60", Info: info, ManifestURL: defaultUpdateManifestURL, FallbackURL: defaultUpdateFallbackURL, HTTPClient: &http.Client{Transport: rt}, ApplyBinary: func(_ string, p []byte) error { applied = p; return nil }})
	want(t, c == exitOK && r.Status == "updated" && string(applied) == string(payload), "artifact fallback: %d %+v", c, r)
	want(t, !validateUpdateHTTPURL("http://updates.evolocal.ai/latest.json") && !validateUpdateHTTPURL("https://user:pass@updates.evolocal.ai/latest.json") && validateUpdateHTTPURL("http://127.0.0.1:8080/latest.json"), "URL policy")
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/payload", http.StatusFound)
	}))
	defer redirSrv.Close()
	_, c = execUp(updateOptions{Check: true, ManifestURL: redirSrv.URL + "/latest.json", CurrentVersion: "0.0.60", Info: info, HTTPClient: redirSrv.Client()})
	want(t, c == exitError, "untrusted redirect: %d", c)
	bin := sharedInferyardBin(t)
	c, _, stderr := runCLICmd(t, bin, nil, "update", "--version", "1.2.3-bad")
	want(t, c == exitBlocked && strings.Contains(stderr, "invalid --version"), "invalid --version: %d %q", c, stderr)
	srv999, _ := newUpdateFixtureServer(t, "9.9.9", []byte("new-payload"), "")
	c, stdout, stderr := runCLICmd(t, bin, nil, "update", "--check", "--json", "--manifest-url", srv999.URL+"/latest.json")
	var out updateResult
	want(t, json.Unmarshal([]byte(strings.TrimSpace(stdout)), &out) == nil && c == exitOK && out.Status == "update_available" && out.TargetVersion == "9.9.9", "CLI update --check: %d %s %+v", c, stderr, out)
}
