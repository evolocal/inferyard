package clientconnect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

func TestPropB84516DefaultProbeVersionExitStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell probe script test")
	}
	script := "#!/bin/sh\n" +
		"emit() { i=0; while [ \"$i\" -lt \"$3\" ]; do printf '\\n'; i=$((i+1)); done; printf '%s\\n' \"$4\"; [ -n \"$5\" ] && printf '%s\\n' \"$5\"; }\n" +
		"case \"$2\" in\n" +
		"  stdout) emit \"$@\" ;;\n" +
		"  stderr) emit \"$@\" >&2 ;;\n" +
		"  both) emit \"$@\"; printf '%s\\n' \"$5\" >&2 ;;\n" +
		"esac\n" +
		"exit \"$1\"\n"
	binPath := filepath.Join(t.TempDir(), "probe-helper")
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write probe helper: %v", err)
	}

	lineGen := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._:/ -]{0,85}[A-Za-z0-9]`)
	rapid.Check(t, func(t *rapid.T) {
		exitCode := 0
		if rapid.Bool().Draw(t, "non_zero") {
			exitCode = rapid.IntRange(1, 125).Draw(t, "exit_code")
		}
		mode := rapid.SampledFrom([]string{"stdout", "stderr", "both"}).Draw(t, "mode")
		blanks := rapid.IntRange(0, 2).Draw(t, "blanks")
		coreLine := lineGen.Draw(t, "line1")
		line1 := strings.Repeat(" ", rapid.IntRange(0, 2).Draw(t, "pad_l")) + coreLine + strings.Repeat(" ", rapid.IntRange(0, 2).Draw(t, "pad_r"))
		line2 := ""
		if rapid.Bool().Draw(t, "has_line2") {
			line2 = lineGen.Draw(t, "line2")
		}

		args := []string{strconv.Itoa(exitCode), mode, strconv.Itoa(blanks), line1, line2}
		got := defaultProbeVersion(context.Background(), binPath, args)
		if exitCode != 0 {
			if got != "" {
				t.Fatalf("defaultProbeVersion(exit=%d, mode=%s) = %q, want empty", exitCode, mode, got)
			}
			return
		}
		want := strings.TrimSpace(coreLine)
		if len(want) > 64 {
			want = want[:64]
		}
		if got != want {
			t.Fatalf("defaultProbeVersion(exit=0, mode=%s) = %q, want %q", mode, got, want)
		}

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if gotCanceled := defaultProbeVersion(canceledCtx, binPath, args); gotCanceled != "" {
			t.Fatalf("defaultProbeVersion(canceled) = %q, want empty", gotCanceled)
		}
	})
}

func TestPropB84519GatewayProbeStrictModelsValidation(t *testing.T) {
	type probeState struct {
		hCode, mCode int
		hBody, mBody string
	}
	var mu sync.Mutex
	var st probeState
	setState := func(next probeState) {
		mu.Lock()
		st = next
		mu.Unlock()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cur := st
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(cur.hCode)
			_, _ = io.WriteString(w, cur.hBody)
		case "/v1/models":
			w.WriteHeader(cur.mCode)
			_, _ = io.WriteString(w, cur.mBody)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	port, _ := strconv.Atoi(u.Port())
	healthyJSON := fmt.Sprintf(`{"status":"ok","running":true,"base_url":"%s/v1"}`, srv.URL)
	badPayloads := []string{
		"null", "{}", `{"object":"list"}`, `{"data":null}`, `{"data":"oops"}`,
		`{"data":123}`, `{"data":{}}`, "[]", `{"data":[123]}`, `{"data":["bad"]}`, `{"data":[{"id":"trunc"`,
	}
	modelIDGen := rapid.StringMatching(`[a-z][a-z0-9._-]{1,10}`)

	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		healthOK := rapid.Bool().Draw(t, "health_ok")
		badStatus := rapid.SampledFrom([]int{http.StatusOK, http.StatusInternalServerError, http.StatusBadGateway}).Draw(t, "bad_status")
		badBody := rapid.SampledFrom(badPayloads).Draw(t, "bad_body")
		if badStatus != http.StatusOK {
			badBody = `{"error":"upstream failed"}`
		}
		hCode, hBody := http.StatusNotFound, `{}`
		if healthOK {
			hCode, hBody = http.StatusOK, healthyJSON
		}
		setState(probeState{hCode: hCode, hBody: hBody, mCode: badStatus, mBody: badBody})
		if info, err := ProbeLocalGateway(ctx, srv.URL); err == nil {
			t.Fatalf("ProbeLocalGateway accepted invalid /v1/models (healthOK=%v status=%d body=%s): %+v", healthOK, badStatus, badBody, info)
		}
		setState(probeState{hCode: http.StatusOK, hBody: healthyJSON, mCode: badStatus, mBody: badBody})
		if info, err := probeLocalGatewayWithOptions(ctx, "", gatewayProbeOptions{
			client: srv.Client(), host: "127.0.0.1", startPort: port, endPort: port,
		}); err == nil {
			t.Fatalf("port scan accepted broken /v1/models (status=%d body=%s): %+v", badStatus, badBody, info)
		}

		n := rapid.IntRange(0, 5).Draw(t, "n_models")
		rawEntries := make([]map[string]any, 0, n+2)
		var wantIDs []string
		seen := map[string]bool{}
		for i := range n {
			id := modelIDGen.Draw(t, fmt.Sprintf("mid_%d", i))
			rawEntries = append(rawEntries, map[string]any{"id": id})
			if !seen[id] && id != DefaultCurrentModel {
				seen[id] = true
				wantIDs = append(wantIDs, id)
			}
			if rapid.Bool().Draw(t, fmt.Sprintf("dup_%d", i)) {
				rawEntries = append(rawEntries, map[string]any{"id": id})
			}
		}
		if rapid.Bool().Draw(t, "add_blank") {
			rawEntries = append(rawEntries, map[string]any{"id": "   "})
		}
		if rapid.Bool().Draw(t, "add_current") {
			rawEntries = append(rawEntries, map[string]any{"id": DefaultCurrentModel})
		}
		validJSON, _ := json.Marshal(map[string]any{"object": "list", "data": rawEntries})
		setState(probeState{hCode: http.StatusOK, hBody: healthyJSON, mCode: http.StatusOK, mBody: string(validJSON)})
		info, err := ProbeLocalGateway(ctx, srv.URL)
		if err != nil || !info.Running {
			t.Fatalf("ProbeLocalGateway(valid) failed: info=%+v err=%v", info, err)
		}
		gotIDs := make([]string, 0, len(info.Routes))
		for _, r := range info.Routes {
			gotIDs = append(gotIDs, r.ModelID)
		}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("ProbeLocalGateway routes = %v, want %v", gotIDs, wantIDs)
		}
	})
}

func TestPropG41JoinDarwinPathAndBundleResolution(t *testing.T) {
	segGen := rapid.StringMatching(`[A-Za-z0-9._ -]{1,12}`).Filter(func(s string) bool {
		tr := strings.TrimSpace(s)
		return tr != "" && tr != "." && tr != ".."
	})

	rapid.Check(t, func(t *rapid.T) {
		baseSegs := rapid.SliceOfN(segGen, 1, 3).Draw(t, "base_segs")
		relSegs := rapid.SliceOfN(segGen, 1, 3).Draw(t, "rel_segs")
		posixBase := "/" + strings.Join(baseSegs, "/")
		if rapid.Bool().Draw(t, "extra_slash") {
			posixBase = "/" + posixBase
		}
		rel := strings.Join(relSegs, "/")

		got := joinDarwinPath(posixBase, rel)
		if want := path.Join(posixBase, rel); got != want || !strings.HasPrefix(got, "/") || strings.Contains(got, `\`) {
			t.Fatalf("joinDarwinPath(%q, %q) = %q, want POSIX %q", posixBase, rel, got, want)
		}

		nonPosixBase := rapid.SampledFrom([]string{`C:\Users\dev\Applications`, "Applications", strings.Join(baseSegs, "/")}).Draw(t, "non_posix_base")
		if gotNon := joinDarwinPath(nonPosixBase, rel); gotNon != filepath.Join(nonPosixBase, rel) {
			t.Fatalf("joinDarwinPath(%q, %q) = %q, want %q", nonPosixBase, rel, gotNon, filepath.Join(nonPosixBase, rel))
		}

		spec := rapid.SampledFrom(darwinTerminalCatalog).Draw(t, "spec")
		appName := rapid.SampledFrom(spec.appNames).Draw(t, "app_name")
		wantBundle := path.Join("/Applications", appName)
		wantCLI := ""
		if spec.bundleCLI != "" {
			wantCLI = path.Join(wantBundle, spec.bundleCLI)
		}

		var statPaths []string
		deps := terminalLaunchDeps{
			goos:        "darwin",
			userHomeDir: func() (string, error) { return "", errors.New("no home") },
			lookPath:    func(string) (string, error) { return "", errors.New("missing") },
			stat: func(p string) (os.FileInfo, error) {
				statPaths = append(statPaths, p)
				if p == wantBundle {
					return fakeFileInfo{name: appName, dir: true}, nil
				}
				if wantCLI != "" && p == wantCLI {
					return fakeFileInfo{name: path.Base(wantCLI), dir: false}, nil
				}
				return nil, os.ErrNotExist
			},
		}

		gotPath, isBundle := resolveDarwinTerminalPath(spec, deps)
		if !isBundle || gotPath != wantBundle {
			t.Fatalf("resolveDarwinTerminalPath(%s) = (%q, %v), want (%q, true)", spec.id, gotPath, isBundle, wantBundle)
		}
		if wantCLI != "" && resolveDarwinBundleCLI(spec, gotPath, true, deps) != wantCLI {
			t.Fatalf("resolveDarwinBundleCLI(%s) != %q", spec.id, wantCLI)
		}
		if slices.ContainsFunc(statPaths, func(sp string) bool { return !strings.HasPrefix(sp, "/") || strings.Contains(sp, `\`) }) {
			t.Fatalf("darwin stat paths violated POSIX slash invariant: %v", statPaths)
		}
	})
}

func TestPropG46DynamicContextTemplateRendering(t *testing.T) {
	modelGen := rapid.StringMatching(`[a-z][a-z0-9._-]{1,12}`)
	rapid.Check(t, func(t *rapid.T) {
		port := rapid.IntRange(11435, 19999).Draw(t, "port")
		model := modelGen.Draw(t, "model")
		gw := GatewayInfo{
			BaseURL: fmt.Sprintf("http://127.0.0.1:%d/v1", port), Running: true, CurrentModel: model,
			Routes: []GatewayRoute{{ModelID: model, UpstreamModel: model, IsCurrent: true}},
		}
		rendered := renderTemplate("{{context_window}} {{max_output_tokens}} {{auto_compact_limit}}", buildTemplateVars(gw, "/tmp/cfg"), false)
		fields := strings.Fields(rendered)
		if strings.Contains(rendered, "{{") || len(fields) != 3 {
			t.Fatalf("renderTemplate left unreplaced or malformed context vars: %q", rendered)
		}
		ctxW, err1 := strconv.ParseInt(fields[0], 10, 64)
		maxOut, err2 := strconv.ParseInt(fields[1], 10, 64)
		compact, err3 := strconv.ParseInt(fields[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || ctxW <= 0 || maxOut <= 0 || maxOut >= ctxW || compact <= 0 || compact >= ctxW {
			t.Fatalf("invalid rendered limits %q: ctx=%d maxOut=%d compact=%d", rendered, ctxW, maxOut, compact)
		}
		codexRaw, ok := Lookup("codex")
		if !ok {
			t.Fatal("codex builtin missing")
		}
		spec := cloneClientSpec(codexRaw.(*DeclarativeConnector).spec)
		conn, err := newDeclarativeConnectorWithDeps(&spec, false, declarativeDeps{
			lookPath:    func(string) (string, error) { return "/usr/local/bin/codex", nil },
			userHomeDir: func() (string, error) { return "/tmp/iy-g46", nil },
			getenv:      func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("newDeclarativeConnectorWithDeps(codex): %v", err)
		}
		plan, err := PrepareLaunch(context.Background(), conn, gw, LaunchOptions{})
		if err != nil {
			t.Fatalf("PrepareLaunch(codex): %v", err)
		}
		if !slices.Contains(plan.Args, fmt.Sprintf("model_context_window=%d", ctxW)) ||
			!slices.Contains(plan.Args, fmt.Sprintf("model_auto_compact_token_limit=%d", compact)) {
			t.Fatalf("codex PrepareLaunch missing dynamic context args: %v", plan.Args)
		}
	})
}

func TestPropG46ContextWindowLimitsAndPrecedence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx1, ctx2 := rapid.Int64Range(-1000, 1<<30).Draw(t, "ctx1"), rapid.Int64Range(0, 1<<30).Draw(t, "ctx2")
		out1, cmp1 := computeMaxOutputTokens(ctx1), computeAutoCompactLimit(ctx1)
		if out1 < minMaxOutputTokens || out1 > maxMaxOutputTokens || cmp1 < minAutoCompactLimit {
			t.Fatalf("limits out of range for ctx=%d: out=%d compact=%d", ctx1, out1, cmp1)
		}
		if ctx1 > 1024 && (out1 >= ctx1 || cmp1 >= ctx1 || out1 > cmp1) {
			t.Fatalf("bounds violated for ctx=%d: out=%d compact=%d", ctx1, out1, cmp1)
		}
		if ctx1 <= 1024 && (out1 != 1024 || cmp1 != 1024) {
			t.Fatalf("small ctx=%d expected 1024 clamp, got out=%d compact=%d", ctx1, out1, cmp1)
		}
		lo, hi := min(max(int64(0), ctx1), ctx2), max(max(int64(0), ctx1), ctx2)
		if computeMaxOutputTokens(lo) > computeMaxOutputTokens(hi) || computeAutoCompactLimit(lo) > computeAutoCompactLimit(hi) {
			t.Fatalf("non-monotonic limits for %d <= %d", lo, hi)
		}

		nRoutes := rapid.IntRange(0, 5).Draw(t, "n_routes")
		routes := make([]GatewayRoute, nRoutes)
		for i := range nRoutes {
			id, up, rcw := fmt.Sprintf("m%d", i), fmt.Sprintf("m%d", i), int64(0)
			if rapid.Bool().Draw(t, fmt.Sprintf("diff_up_%d", i)) {
				up = fmt.Sprintf("up%d", i)
			}
			if rapid.Bool().Draw(t, fmt.Sprintf("has_rcw_%d", i)) {
				rcw = rapid.Int64Range(1024, 1<<20).Draw(t, fmt.Sprintf("rcw_%d", i))
			}
			routes[i] = GatewayRoute{ModelID: id, UpstreamModel: up, ContextWindow: rcw, IsCurrent: rapid.Bool().Draw(t, fmt.Sprintf("cur_%d", i))}
		}
		gwCtx := int64(0)
		if rapid.Bool().Draw(t, "has_gw_ctx") {
			gwCtx = rapid.Int64Range(1024, 1<<20).Draw(t, "gw_ctx")
		}
		curModel := rapid.SampledFrom([]string{"", "current", "m0", "m1", "up0", "unknown"}).Draw(t, "cur_model")
		gw := GatewayInfo{CurrentModel: curModel, ContextWindow: gwCtx, Routes: routes}

		want := int64(0)
		pickRoute := func(match func(GatewayRoute) bool) {
			for _, r := range routes {
				if want == 0 && r.ContextWindow > 0 && match(r) {
					want = r.ContextWindow
				}
			}
		}
		if curModel != "" && curModel != defaultCurrentModel {
			pickRoute(func(r GatewayRoute) bool { return r.ModelID == curModel || r.UpstreamModel == curModel })
		}
		if want == 0 && gwCtx > 0 {
			want = gwCtx
		}
		pickRoute(func(r GatewayRoute) bool { return r.IsCurrent })
		pickRoute(func(GatewayRoute) bool { return true })
		if want == 0 {
			want = defaultContextWindow
		}
		if got := resolveContextWindow(gw); got != want || got <= 0 {
			t.Fatalf("resolveContextWindow(%+v) = %d, want %d", gw, got, want)
		}
		if nRoutes > 0 {
			orig, target := slices.Clone(gw.Routes), routes[nRoutes-1]
			sw := WithModel(gw, target.ModelID)
			if sw.CurrentModel != target.ModelID || (target.ContextWindow > 0 && sw.ContextWindow != target.ContextWindow) || !slices.Equal(gw.Routes, orig) {
				t.Fatalf("WithModel invariant failed: sw=%+v target=%+v", sw, target)
			}
		}
	})
}

func TestPropG46NormalizeTerminalIDAndMergeProcessEnv(t *testing.T) {
	aliases := map[string]string{
		"": "", "auto": "", "default": "", "system": "",
		"terminal.app": "terminal", "con.app": "con",
		"con beta": "con-beta", "con beta.app": "con-beta", "con-beta": "con-beta", "con_beta": "con-beta",
		"iterm": "iterm2", "iterm.app": "iterm2", "iterm2": "iterm2",
		"wt": "windows-terminal", "wt.exe": "windows-terminal", "windows_terminal": "windows-terminal", "windows-terminal": "windows-terminal",
		"powershell": "pwsh", "pwsh.exe": "pwsh", "cmd.exe": "cmd",
	}
	aliasKeys := slices.Sorted(maps.Keys(aliases))
	keyGen, valGen := rapid.StringMatching(`[A-Z][A-Z0-9_]{1,7}`), rapid.StringMatching(`[a-zA-Z0-9._:/-]{1,14}`)

	rapid.Check(t, func(t *rapid.T) {
		raw := rapid.SampledFrom(aliasKeys).Draw(t, "alias")
		var cased strings.Builder
		for i := range len(raw) {
			ch := raw[i]
			if ch >= 'a' && ch <= 'z' && rapid.Bool().Draw(t, fmt.Sprintf("up_%d", i)) {
				ch = ch - 'a' + 'A'
			}
			cased.WriteByte(ch)
		}
		in := rapid.SampledFrom([]string{"", " ", "\t ", "\n"}).Draw(t, "ws_l") + cased.String() + rapid.SampledFrom([]string{"", " ", " \t", "\n"}).Draw(t, "ws_r")
		if got := NormalizeTerminalID(in); got != aliases[raw] || NormalizeTerminalID(got) != got {
			t.Fatalf("NormalizeTerminalID(%q) = %q, want %q", in, got, aliases[raw])
		}
		arb := rapid.StringMatching(`[A-Za-z0-9 _.-]{0,16}`).Draw(t, "arb")
		if n := NormalizeTerminalID(arb); n != strings.ToLower(strings.TrimSpace(n)) || NormalizeTerminalID(n) != n {
			t.Fatalf("NormalizeTerminalID(%q) = %q not canonical/idempotent", arb, n)
		}

		goos := rapid.SampledFrom([]string{"darwin", "linux", "windows"}).Draw(t, "goos")
		sameKey := func(a, b string) bool { return (goos == "windows" && strings.EqualFold(a, b)) || a == b }
		nKeys := rapid.IntRange(2, 6).Draw(t, "n_keys")
		pool := make([]string, 0, nKeys)
		for len(pool) < nKeys {
			if k := keyGen.Draw(t, fmt.Sprintf("ek_%d", len(pool))); !slices.Contains(pool, k) {
				pool = append(pool, k)
			}
		}
		var base, unset []string
		overrides := map[string]string{}
		for i, k := range pool {
			bk := k
			if rapid.Bool().Draw(t, fmt.Sprintf("lower_base_%d", i)) {
				bk = strings.ToLower(k)
			}
			if rapid.Bool().Draw(t, fmt.Sprintf("in_base_%d", i)) {
				base = append(base, bk+"="+valGen.Draw(t, fmt.Sprintf("bv_%d", i)))
			}
			if rapid.Bool().Draw(t, fmt.Sprintf("in_unset_%d", i)) {
				unset = append(unset, k)
			}
			if rapid.Bool().Draw(t, fmt.Sprintf("in_over_%d", i)) {
				overrides[k] = valGen.Draw(t, fmt.Sprintf("ov_%d", i))
			}
		}
		baseCopy, unsetCopy, overCopy := slices.Clone(base), slices.Clone(unset), maps.Clone(overrides)
		merged := mergeProcessEnv(base, unset, overrides, goos)
		if !slices.Equal(base, baseCopy) || !slices.Equal(unset, unsetCopy) || !maps.Equal(overrides, overCopy) {
			t.Fatalf("mergeProcessEnv mutated caller inputs")
		}
		hasOverride := func(k string) bool {
			return slices.ContainsFunc(slices.Collect(maps.Keys(overrides)), func(ok string) bool { return sameKey(ok, k) })
		}
		for _, uk := range unset {
			if !hasOverride(uk) && slices.ContainsFunc(merged, func(e string) bool { ek, _, _ := strings.Cut(e, "="); return sameKey(ek, uk) }) {
				t.Fatalf("mergeProcessEnv(goos=%s) leaked unset key %q in %v", goos, uk, merged)
			}
		}
		for ok, ov := range overrides {
			if !slices.Contains(merged, ok+"="+ov) {
				t.Fatalf("mergeProcessEnv(goos=%s) missing override %s=%s in %v", goos, ok, ov, merged)
			}
		}
		for _, orig := range base {
			bk, _, _ := strings.Cut(orig, "=")
			if !slices.ContainsFunc(unset, func(u string) bool { return sameKey(bk, u) }) && !hasOverride(bk) && !slices.Contains(merged, orig) {
				t.Fatalf("mergeProcessEnv(goos=%s) dropped untouched base entry %q from %v", goos, orig, merged)
			}
		}
		if len(unset) > 0 && len(overrides) > 0 {
			plan := LaunchPlan{Binary: "/usr/local/bin/dima", UnsetEnv: append(slices.Clone(unset), unset[0]), Env: overrides, Interactive: true}
			posix, win := buildPOSIXLaunchScript(plan), buildWindowsLaunchScript(plan)
			for _, uk := range unset {
				if !strings.Contains(posix, "unset "+uk+"\n") || !strings.Contains(win, "set "+uk+"=\r\n") {
					t.Fatalf("launch script missing unset %s", uk)
				}
			}
		}
	})
}
