package agentbench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"

	"inferyard/internal/proxy"
)

type propProbeDriver struct {
	id  string
	run func(context.Context, DriverRunRequest) (DriverRunOutcome, error)
}

func (d propProbeDriver) ID() string                                              { return d.id }
func (d propProbeDriver) DisplayName() string                                     { return d.id }
func (d propProbeDriver) BaseOverheadBytes() int                                  { return 0 }
func (d propProbeDriver) DefaultProtocolMode(map[string]string) proxy.ProtocolMode { return proxy.ProtocolModeNativeChat }
func (d propProbeDriver) Detect(context.Context, string) DriverInfo {
	return DriverInfo{ID: d.id, DisplayName: d.id, Available: true, Version: "1.0.0"}
}
func (d propProbeDriver) Run(ctx context.Context, req DriverRunRequest) (DriverRunOutcome, error) {
	return d.run(ctx, req)
}

func propMustWrite(rt *rapid.T, path, content string, perm os.FileMode) {
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		rt.Fatalf("write %s: %v", path, err)
	}
}

func propSendProxyTurn(t *testing.T, baseURL, token string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions",
		bytes.NewReader([]byte(`{"model":"demo","messages":[{"role":"user","content":"hi"}]}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("proxy HTTP %d", resp.StatusCode)
	}
}

func TestPropStripPythonCommentsPreservesCodeAndFStringExprs(t *testing.T) {
	ws := t.TempDir()
	srcDir := filepath.Join(ws, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	quotaPath, cachePath := filepath.Join(srcDir, "quota_guard.py"), filepath.Join(srcDir, "cache_router.py")
	decoyQuotaGen := rapid.SampledFrom([]string{"used <= limit", "limit >= used", "not (used > limit)"})
	volatileGen := rapid.SampledFrom([]string{"time.time()", "request_timestamp", "uuid", "monotonic", "datetime.now()"})
	sepGen, pfxGen := rapid.SampledFrom([]string{"#", ":", "/", "|", "#:#"}), rapid.SampledFrom([]string{"", "r", "f", "fr", "rf"})
	templates := []string{
		"def is_within_budget(used, limit):\n    return False  # %s\n",
		"def is_within_budget(used, limit):\n    \"\"\"Check %s\"\"\"\n    return (used > limit)\n",
		"def is_within_budget(used, limit):\n    msg = '%s'\n    return False\n",
		"def is_within_budget(used, limit):\n    msg = f\"%s: {used}\"\n    return False\n",
		"def is_within_budget(used, limit):\n    msg = r\"%s\"\n    return ((used > limit))\n",
	}

	rapid.Check(t, func(rt *rapid.T) {
		brokenSrc := fmt.Sprintf(templates[rapid.IntRange(0, len(templates)-1).Draw(rt, "quotaMode")], decoyQuotaGen.Draw(rt, "decoyQuota"))
		propMustWrite(rt, quotaPath, brokenSrc, 0o644)
		if res := checkBug03QuotaGuard(ws); res.Passed {
			rt.Fatalf("broken quota_guard false-passed on:\n%s", brokenSrc)
		}
		vol, sep := volatileGen.Draw(rt, "volatile"), sepGen.Draw(rt, "sep")
		validCache := fmt.Sprintf("def build_cache_key(tenant_id, prefix_version, route_key):\n    \"\"\"Removed %s.\"\"\"\n    return f\"{tenant_id}%s{prefix_version}%s{route_key}\"  # %s\n", vol, sep, sep, vol)
		propMustWrite(rt, cachePath, validCache, 0o644)
		if res := checkBug02CacheRouter(ws); !res.Passed {
			rt.Fatalf("valid cache_router false-failed (%+v) on:\n%s", res, validCache)
		}
		volCache := fmt.Sprintf("def build_cache_key(tenant_id, prefix_version, route_key):\n    return f\"{tenant_id}:{prefix_version}:{route_key}:{%s}\"\n", vol)
		propMustWrite(rt, cachePath, volCache, 0o644)
		if res := checkBug02CacheRouter(ws); res.Passed {
			rt.Fatalf("volatile f-string expr false-passed on:\n%s", volCache)
		}
		tok := rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "commentTok")
		codeTok := rapid.StringMatching(`[a-z]{3,8}`).Filter(func(s string) bool {
			return !strings.Contains(s, tok) && !strings.Contains(tok, s)
		}).Draw(rt, "codeTok")
		snippet := fmt.Sprintf("%s = %s\"hello #%s\"  # %s\n", codeTok, pfxGen.Draw(rt, "pfx"), tok, tok)
		if stripped := stripPythonComments(snippet); !strings.Contains(stripped, codeTok) || strings.Contains(stripped, tok) {
			rt.Fatalf("stripPythonComments(%q) = %q", snippet, stripped)
		}
	})
}

func TestPropComputeColdPrefillRequiresHTTP200(t *testing.T) {
	non200Gen := rapid.OneOf(rapid.SampledFrom([]int{0, 201, 204, 400, 401, 403, 404, 429, 500, 502, 503}), rapid.IntRange(201, 599))

	rapid.Check(t, func(rt *rapid.T) {
		isOK, status := rapid.Bool().Draw(rt, "isOK"), 200
		if !isOK {
			status = non200Gen.Draw(rt, "non200")
		}
		ttftMS, promptTok, useEngine := rapid.Float64Range(10, 5000).Draw(rt, "ttftMS"), rapid.Int64Range(100, 100000).Draw(rt, "promptTok"), rapid.Bool().Draw(rt, "useEngine")
		t1 := proxy.TurnRecord{TurnIndex: 1, PrimaryIndex: 1, Role: proxy.TurnRolePrimary, HTTPStatus: status, TTFTMS: float64Ptr(ttftMS), PromptTokens: int64Ptr(promptTok)}
		if useEngine {
			t1.EngineTimings = &proxy.EngineTimings{PromptN: int64Ptr(promptTok), PromptMS: float64Ptr(ttftMS), PromptPerSecond: float64Ptr(rapid.Float64Range(50, 20000).Draw(rt, "engPPS"))}
		}
		turns := []proxy.TurnRecord{t1}
		for i := 0; i < rapid.IntRange(0, 3).Draw(rt, "extra"); i++ {
			turns = append(turns, proxy.TurnRecord{TurnIndex: i + 2, HTTPStatus: 200, TTFTMS: float64Ptr(100), PromptTokens: int64Ptr(1000)})
		}
		tps, ttftS, src := computeColdPrefill(turns)
		if !isOK {
			if tps != nil || ttftS != nil || src != nil {
				rt.Fatalf("HTTP %d turn 1 yielded non-nil cold prefill (%v, %v, %v)", status, tps, ttftS, src)
			}
			return
		}
		wantSrc := PrefillSourceClientTTFT
		if useEngine {
			wantSrc = PrefillSourceEngine
		}
		if tps == nil || *tps <= 0 || ttftS == nil || src == nil || *src != wantSrc {
			rt.Fatalf("HTTP 200 turn 1 cold prefill = (%v, %v, %v), want src=%q", tps, ttftS, src, wantSrc)
		}
	})
}

func TestPropReadTelemetrySummaryFailsClosedOnCorruptRows(t *testing.T) {
	dir := t.TempDir()
	telPath := filepath.Join(dir, "telemetry.jsonl")
	metricGen := rapid.SampledFrom([]string{"service_rss", "service_gpu_memory", "system_mem_available"})

	rapid.Check(t, func(rt *rapid.T) {
		nValid := rapid.IntRange(0, 5).Draw(rt, "nValid")
		var lines []string
		var wantSamples int
		var wantRSS, wantVRAM, wantMinAvail *int64

		for i := 0; i < nValid; i++ {
			m := metricGen.Draw(rt, fmt.Sprintf("m_%d", i))
			if rapid.Bool().Draw(rt, fmt.Sprintf("null_%d", i)) {
				lines = append(lines, fmt.Sprintf(`{"metric_name":%q,"value":null}`, m))
				continue
			}
			v := rapid.Int64Range(0, 1<<40).Draw(rt, fmt.Sprintf("v_%d", i))
			lines = append(lines, fmt.Sprintf(`{"metric_name":%q,"value":%d}`, m, v))
			wantSamples++
			if m == "service_rss" && (wantRSS == nil || v > *wantRSS) {
				wantRSS = int64Ptr(v)
			} else if m == "service_gpu_memory" && (wantVRAM == nil || v > *wantVRAM) {
				wantVRAM = int64Ptr(v)
			} else if m == "system_mem_available" && (wantMinAvail == nil || v < *wantMinAvail) {
				wantMinAvail = int64Ptr(v)
			}
		}

		injectCorrupt := rapid.Bool().Draw(rt, "injectCorrupt")
		if injectCorrupt {
			badLines := []string{
				`{"metric_name":"service_rss","value":123`,
				"not-json-" + rapid.StringMatching(`[a-z]{3,10}`).Draw(rt, "junk"),
				"null", "[]", `{"metric_name":"service_rss","value":"bad"}`,
				fmt.Sprintf(`{"metric_name":"service_rss","value":%d}`, rapid.Int64Range(-1_000_000, -1).Draw(rt, "negV")),
				`{"metric_name":"service_rss","value":true}`, `{"metric_name":"service_rss","value":1e400}`,
			}
			lines = slices.Insert(lines, rapid.IntRange(0, len(lines)).Draw(rt, "badPos"), badLines[rapid.IntRange(0, len(badLines)-1).Draw(rt, "badKind")])
		}

		propMustWrite(rt, telPath, strings.Join(lines, "\n")+"\n", 0o600)
		got, err := readTelemetrySummary(dir)
		if injectCorrupt {
			if err == nil || got != (ResourceSummary{}) {
				rt.Fatalf("corrupt telemetry must fail with zero summary: got=%+v err=%v", got, err)
			}
			return
		}
		if err != nil || got.SamplesCount != wantSamples || !equalInt64Ptr(got.PeakRSSBytes, wantRSS) || !equalInt64Ptr(got.PeakVRAMBytes, wantVRAM) || !equalInt64Ptr(got.MinMemAvailableBytes, wantMinAvail) {
			rt.Fatalf("valid telemetry mismatch: got=%+v err=%v", got, err)
		}
	})
}

func TestPropNormalizeVersionPreservesUTF8AndRuneLimit(t *testing.T) {
	runeGen := rapid.SampledFrom([]rune{'a', '9', '.', '-', ' ', '\t', '版', '本', '测', '试', '🚀', 'β', 'Ω'})
	mbGen := rapid.SampledFrom([]rune{'版', '本', '测', '试', '🚀', 'β', 'Ω', 'a'})

	rapid.Check(t, func(rt *rapid.T) {
		parts := make([]string, rapid.IntRange(1, 4).Draw(rt, "nLines"))
		longFirst := rapid.Bool().Draw(rt, "longFirst")
		for i := range parts {
			if i == 0 && longFirst {
				parts[i] = string(rapid.SliceOfN(mbGen, 30, 90).Draw(rt, "longLine"))
			} else {
				parts[i] = string(rapid.SliceOfN(runeGen, 0, 90).Draw(rt, fmt.Sprintf("line_%d", i)))
			}
		}
		raw := strings.Join(parts, "\n")
		got := normalizeVersion(raw)
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) > 64 {
			rt.Fatalf("normalizeVersion invalid UTF-8 or >64 runes: %q", got)
		}
		want := "unknown"
		for _, p := range parts {
			if tr := strings.TrimSpace(p); tr != "" {
				rs := []rune(tr)
				if len(rs) > 64 {
					rs = rs[:64]
				}
				want = string(rs)
				break
			}
		}
		if got != want {
			rt.Fatalf("normalizeVersion(%q) = %q, want %q", raw, got, want)
		}
	})
}

func TestPropRunBlocksSealingOnTurnsLogWriteFailure(t *testing.T) {
	t.Setenv("PATH", "")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/tokenize") {
			_, _ = io.WriteString(w, `{"tokens":[1,2,3,4]}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"demo","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}`)
	}))
	defer upstream.Close()

	origExt := activeDrivers.Load()
	t.Cleanup(func() { activeDrivers.Store(origExt) })
	baseDir, seq := t.TempDir(), 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		preTurns := rapid.IntRange(0, 2).Draw(rt, "preTurns")
		failTurns := rapid.IntRange(0, 3).Draw(rt, "failTurns")
		exitCode := rapid.IntRange(0, 1).Draw(rt, "exitCode")

		if errs := SetExternalDrivers([]Driver{propProbeDriver{
			id: "prop-turns-probe",
			run: func(_ context.Context, req DriverRunRequest) (DriverRunOutcome, error) {
				turnsPath, backupPath := filepath.Join(req.RunDir, "turns.jsonl"), filepath.Join(req.RunDir, "turns.jsonl.bak")
				for i := 0; i < preTurns; i++ {
					propSendProxyTurn(t, req.ProxyBaseURL, req.ProxyAuthToken)
				}
				if failTurns > 0 {
					_, existed := os.Stat(turnsPath)
					if existed == nil {
						_ = os.Rename(turnsPath, backupPath)
					}
					if err := os.Mkdir(turnsPath, 0o755); err != nil {
						return DriverRunOutcome{ExitCode: 1}, err
					}
					for i := 0; i < failTurns; i++ {
						propSendProxyTurn(t, req.ProxyBaseURL, req.ProxyAuthToken)
					}
					_ = os.Remove(turnsPath)
					if existed == nil {
						_ = os.Rename(backupPath, turnsPath)
					}
				}
				return DriverRunOutcome{ExitCode: exitCode}, nil
			},
		}}); len(errs) > 0 {
			rt.Fatalf("SetExternalDrivers: %v", errs)
		}

		runDir := filepath.Join(baseDir, fmt.Sprintf("run-%d", seq))
		defer func() { _ = os.RemoveAll(runDir) }()
		res, err := Run(context.Background(), RunOptions{
			RunDir: runDir, UpstreamBaseURL: upstream.URL, ServedModel: "demo",
			AgentID: "prop-turns-probe", ContextTier: Tier128K, Timeout: 15 * time.Second, TargetStartOverrideTokens: 100,
		})
		_, manErr := os.Stat(filepath.Join(runDir, "manifest.json"))
		if failTurns > 0 {
			wantSub := fmt.Sprintf("persist turns log (%d write error(s))", failTurns)
			if err == nil || !strings.Contains(err.Error(), wantSub) || !os.IsNotExist(manErr) {
				rt.Fatalf("failTurns=%d: err=%v manErr=%v, want %q and no manifest", failTurns, err, manErr, wantSub)
			}
			return
		}
		if err != nil || res == nil || manErr != nil {
			rt.Fatalf("healthy run failed: err=%v resNil=%v manErr=%v", err, res == nil, manErr)
		}
	})
}

func TestPropCodexDriverExecArgsFeatureDetection(t *testing.T) {
	binDir := t.TempDir()
	srcPath := filepath.Join(binDir, "main.go")
	helperSrc := "package main\nimport (\"encoding/json\"; \"os\"; \"path/filepath\"; \"strings\")\nfunc main() {\n" +
		"\tdir := filepath.Dir(os.Args[0])\n" +
		"\tif len(os.Args) >= 3 && os.Args[1] == \"exec\" && os.Args[2] == \"--help\" {\n" +
		"\t\tif b, err := os.ReadFile(filepath.Join(dir, \"help_exit.txt\")); err == nil && strings.TrimSpace(string(b)) == \"1\" { os.Exit(2) }\n" +
		"\t\thelp, _ := os.ReadFile(filepath.Join(dir, \"help.txt\"))\n" +
		"\t\tif b, err := os.ReadFile(filepath.Join(dir, \"help_stderr.txt\")); err == nil && strings.TrimSpace(string(b)) == \"1\" { _, _ = os.Stderr.Write(help) } else { _, _ = os.Stdout.Write(help) }\n" +
		"\t\treturn\n\t}\n\traw, _ := json.Marshal(os.Args[1:])\n\t_ = os.WriteFile(filepath.Join(dir, \"args.json\"), raw, 0o600)\n}\n"
	if err := os.WriteFile(srcPath, []byte(helperSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	helperBin := filepath.Join(binDir, "fake-codex")
	if runtime.GOOS == "windows" {
		helperBin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", helperBin, srcPath).CombinedOutput(); err != nil {
		t.Fatalf("build fake codex helper: %v\n%s", err, out)
	}

	optFlags := []string{"--strict-config", "--web-search", "--no-read-memories", "--no-subagents", "--ephemeral", "--ignore-rules"}
	delimGen := rapid.SampledFrom([]string{" ", "\t", "\n", ",", "=", "[", "]", "(", ")"})
	decoySufGen := rapid.SampledFrom([]string{"-legacy", "-v2", "_alt", "x"})
	wsDir, runDir := t.TempDir(), t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		helpFails := rapid.Bool().Draw(rt, "helpFails")
		helpBlank := !helpFails && rapid.Bool().Draw(rt, "helpBlank")
		useStderr := rapid.Bool().Draw(rt, "useStderr")
		supported := make(map[string]bool, len(optFlags))
		var hb strings.Builder
		if !helpFails && !helpBlank {
			hb.WriteString("Options:\n")
			for _, f := range optFlags {
				sup := rapid.Bool().Draw(rt, "sup_"+f)
				supported[f] = sup
				if sup {
					hb.WriteString("  " + delimGen.Draw(rt, "ld_"+f) + f + delimGen.Draw(rt, "rd_"+f) + "desc\n")
				} else if rapid.Bool().Draw(rt, "decoy_"+f) {
					hb.WriteString("  " + f + decoySufGen.Draw(rt, "dsuf_"+f) + " desc\n")
				}
			}
		} else if helpBlank {
			hb.WriteString("   \n\t  ")
		}
		flagStr := map[bool]string{false: "0", true: "1"}
		propMustWrite(rt, filepath.Join(binDir, "help_exit.txt"), flagStr[helpFails], 0o600)
		propMustWrite(rt, filepath.Join(binDir, "help_stderr.txt"), flagStr[useStderr], 0o600)
		propMustWrite(rt, filepath.Join(binDir, "help.txt"), hb.String(), 0o600)
		argsPath := filepath.Join(binDir, "args.json")
		_ = os.Remove(argsPath)

		out, err := codexDriver{}.Run(context.Background(), DriverRunRequest{
			BinaryPath: helperBin, WorkspaceDir: wsDir, RunDir: runDir,
			ServedModel: "demo", ProxyBaseURL: "http://127.0.0.1:18080/v1", Timeout: 10 * time.Second,
		})
		if err != nil || out.ExitCode != 0 {
			rt.Fatalf("codexDriver.Run failed: out=%+v err=%v", out, err)
		}
		rawArgs, err := os.ReadFile(argsPath)
		var gotArgs []string
		if err != nil || json.Unmarshal(rawArgs, &gotArgs) != nil {
			rt.Fatalf("read/unmarshal args: err=%v raw=%q", err, string(rawArgs))
		}
		wantArgs := []string{"exec", "--json"}
		for _, f := range optFlags {
			if helpFails || helpBlank || supported[f] {
				wantArgs = append(wantArgs, f)
				if f == "--web-search" {
					wantArgs = append(wantArgs, "disabled")
				}
			}
		}
		wantArgs = append(wantArgs, "--color", "never", "--sandbox", "workspace-write", "--cd", wsDir, "-o", filepath.Join(runDir, "agent-last-message.txt"), "-")
		if !slices.Equal(gotArgs, wantArgs) {
			rt.Fatalf("codex args mismatch (fails=%v blank=%v stderr=%v)\ngot= %v\nwant=%v", helpFails, helpBlank, useStderr, gotArgs, wantArgs)
		}
	})
}

func TestPropUnionModelTimeAndMetricsNullabilityInvariants(t *testing.T) {
	tamperDir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		nValid := rapid.IntRange(1, 10).Draw(rt, "nValid")
		turns := make([]proxy.TurnRecord, 0, nValid+2)
		var covered [121]bool
		var rawSumS, fallbackS float64
		for i := 0; i < nValid; i++ {
			startSec, durSec := rapid.IntRange(1, 100).Draw(rt, fmt.Sprintf("s_%d", i)), rapid.IntRange(1, 20).Draw(rt, fmt.Sprintf("d_%d", i))
			for s := startSec; s < startSec+durSec; s++ {
				covered[s] = true
			}
			rawSumS += float64(durSec)
			turns = append(turns, proxy.TurnRecord{
				TurnIndex: i + 1, Role: proxy.TurnRolePrimary, ProtocolMode: proxy.ProtocolModeNativeChat, HTTPStatus: 200,
				MonotonicStartNS: int64(startSec) * 1_000_000_000, MonotonicEndNS: int64(startSec+durSec) * 1_000_000_000,
				TotalMS: float64Ptr(float64(durSec) * 1000.0),
			})
		}
		if rapid.Bool().Draw(rt, "hasFallback") {
			fbMS := float64(rapid.IntRange(100, 3000).Draw(rt, "fbMS"))
			fallbackS = fbMS / 1000.0
			turns = append(turns, proxy.TurnRecord{
				TurnIndex: nValid + 1, Role: proxy.TurnRoleAuxiliary, ProtocolMode: proxy.ProtocolModeNativeChat,
				HTTPStatus: 200, TotalMS: float64Ptr(fbMS),
			})
		}
		coveredSec := 0
		for _, c := range covered {
			if c {
				coveredSec++
			}
		}
		wantUnion := float64(coveredSec) + fallbackS

		gotUnion, ok := computeUnionModelTimeS(turns)
		if !ok || gotUnion < 0 || math.Abs(gotUnion-wantUnion) > 1e-9 || gotUnion > rawSumS+fallbackS+1e-9 {
			rt.Fatalf("computeUnionModelTimeS = (%v, %v), want %v (rawSum=%v)", gotUnion, ok, wantUnion, rawSumS+fallbackS)
		}
		if gotShuf, okShuf := computeUnionModelTimeS(rapid.Permutation(slices.Clone(turns)).Draw(rt, "perm")); !okShuf || math.Abs(gotShuf-gotUnion) > 1e-9 {
			rt.Fatalf("permutation changed union: %v vs %v", gotShuf, gotUnion)
		}
		if gotDup, okDup := computeUnionModelTimeS(append(slices.Clone(turns), turns[0])); !okDup || math.Abs(gotDup-gotUnion) > 1e-9 {
			rt.Fatalf("duplicating monotonic turn changed union: %v vs %v", gotDup, gotUnion)
		}

		wallTimeS := rawSumS + fallbackS + 10.0
		meta := runMetadataDoc{
			SchemaVersion: SchemaVersion, RunID: "prop-union-run", Suite: SuiteID, Profile: ProfileID, WallTimeS: wallTimeS,
			Agent: AgentInfo{ID: "dima", ProtocolMode: proxy.ProtocolModeNativeChat}, Scenario: ScenarioInfo{ID: DefaultScenarioID, ContextTier: Tier128K},
		}
		metrics, _, _, _ := computeMetricsAndSummary(meta, turns, VerificationResult{})
		if metrics.ModelTimeS == nil || math.Abs(*metrics.ModelTimeS-wantUnion) > 1e-9 ||
			metrics.AgentOverheadS == nil || math.Abs((*metrics.ModelTimeS+*metrics.AgentOverheadS)-wallTimeS) > 1e-9 {
			rt.Fatalf("metrics timing mismatch: model=%v overhead=%v wantUnion=%v wall=%v", metrics.ModelTimeS, metrics.AgentOverheadS, wantUnion, wallTimeS)
		}

		emptyM, _, _, _ := computeMetricsAndSummary(meta, nil, VerificationResult{})
		if emptyM.ColdPrefillTPS != nil || emptyM.ColdTTFTS != nil || emptyM.PrefillSource != nil ||
			emptyM.WarmTTFTP50MS != nil || emptyM.WarmTTFTP95MS != nil || emptyM.CacheHitRate != nil ||
			emptyM.AgentPrefixStability != nil || emptyM.DecodeTPSMedian != nil ||
			emptyM.ValidToolCallRate != nil || emptyM.ModelTimeS != nil || emptyM.AgentOverheadS != nil {
			rt.Fatalf("empty turns must keep all optional metrics nil: %+v", emptyM)
		}

		writeSealedFixture(t, tamperDir, meta, nil, VerificationResult{Assertions: []AssertionResult{}}, nil)
		if res, err := AnalyzeRun(tamperDir); err != nil || res.Metrics.ModelTimeS != nil || res.Metrics.ColdPrefillTPS != nil {
			rt.Fatalf("AnalyzeRun(empty sealed) = (%+v, %v)", res, err)
		}
		victim := rapid.SampledFrom([]string{"run.json", "turns.jsonl", "verification.json"}).Draw(rt, "victim")
		raw, _ := os.ReadFile(filepath.Join(tamperDir, victim))
		propMustWrite(rt, filepath.Join(tamperDir, victim), string(raw)+" ", 0o600)
		if _, err := AnalyzeRun(tamperDir); err == nil {
			rt.Fatalf("AnalyzeRun accepted tampered %s", victim)
		}
	})
}

func equalInt64Ptr(a, b *int64) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}
