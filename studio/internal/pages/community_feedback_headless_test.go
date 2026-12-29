package pages

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func t4WriteSealedRun(t *testing.T, defVer, localPath string, obs map[string]any) string {
	dir := t.TempDir()
	lp, _ := json.Marshal(pick(localPath == "", "/Users/alice/.inferyard/models/SmolLM2-135M-Instruct-Q4_K_M.gguf", localPath))
	files := map[string][]byte{
		"inputs.json":  []byte(`{"documents":{` + pick(defVer != "", `"run":{"payload":{"definition_versions":{"scoring":"`+defVer+`"}}},`, "") + `"config":{"payload":{"generation":{"reasoning_mode":"on"},"model":{"display_name":"SmolLM2 135M Instruct","local_path":` + string(lp) + `,"repo":"local"}}}}}`),
		"events.jsonl": []byte("{\"event_type\":\"score\",\"data\":{\"scorer_version\":\"phase2.v1\"}}\n"),
	}
	if obs != nil {
		line, _ := json.Marshal(map[string]any{"kind": "environment", "stage": "start", "payload": obs})
		files["observations.jsonl"] = append(line, '\n')
	}
	man := map[string]any{}
	for name, raw := range files {
		writeTestFile(t, filepath.Join(dir, name), raw)
		sum := sha256.Sum256(raw)
		man[name] = map[string]any{"sha256": hex.EncodeToString(sum[:]), "bytes": len(raw), "derived": false}
	}
	mRaw, _ := json.Marshal(map[string]any{"schema_version": 3, "sealed": true, "files": man})
	writeTestFile(t, filepath.Join(dir, "manifest.json"), mRaw)
	return dir
}

func t4SignInSharer(t *testing.T, login string) {
	raw, _ := json.Marshal(community.Credentials{SchemaVersion: 1, SupabaseURL: community.SupabaseURL(), UserID: "id-" + login, GitHubLogin: login, AccessToken: "test-" + login})
	writeTestFile(t, community.AuthCredentialsPath(), raw)
	invalidateCommunityAuthDiskCache()
}

func t4CommunityEnv(t *testing.T, page, srvURL string, cap int) (*viewState, chan func()) {
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", srvURL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	s, pending := readyState(page), make(chan func(), cap)
	s.ctx, s.updateWindow = t.Context(), func(fn func()) { pending <- fn }
	return s, pending
}

func t4Wait(t *testing.T, tt *ui.Tester, pending chan func(), label string, cond func() bool) {
	t.Helper()
	if label != "" {
		click(t, tt, label)
	}
	for cond == nil || !cond() {
		drainUpdates(t, pending, 1)
		for len(pending) > 0 {
			(<-pending)()
		}
		settleFrames(tt)
		if cond == nil {
			return
		}
	}
}

type t4MockCommunity struct {
	mu                                                                          sync.Mutex
	profileName, profileBio, subVis, subNote, subStatus, fbStatus, ua, auth, ak string
	subDeleted, fbDeleted                                                       bool
	lastFB                                                                      *community.FeedbackPayload
}

func t4MockCommunityServer(t *testing.T, override func(http.ResponseWriter, *http.Request) bool) (*httptest.Server, *t4MockCommunity) {
	st := &t4MockCommunity{profileName: "Alice Dev", profileBio: "Runs local models on Mac Studio", subVis: "public", subNote: "Metal default preset", subStatus: "approved", fbStatus: "open"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if override != nil && override(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Range", "0-0/1")
		st.mu.Lock()
		defer st.mu.Unlock()
		var bm map[string]string
		if r.Method == http.MethodPatch {
			_ = json.NewDecoder(r.Body).Decode(&bm)
		}
		wr := func(f string, a ...any) { _, _ = fmt.Fprintf(w, f, a...) }
		switch r.URL.Path {
		case "/rest/v1/public_community_aggregates":
			wr(`[{"artifact_id":"qwen3-8b-q4","hardware_class":"apple-m4-max-64gb","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":52.4,"p25_tps":48.0,"p75_tps":56.0,"median_pass_rate":0.92,"sample_count":4,"contributor_count":3,"updated_at":"2026-12-10T00:00:00Z"}]`)
		case "/rest/v1/public_benchmark_submissions":
			wr(`[{"id":101,"artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":54.2,"passed":9,"total":10,"pass_rate":0.9,"hardware_label":"Apple M4 Max 64GB","hardware_class":"apple-m4-max-64gb","visibility":"public","submitter_login":"alice","verified_at":"2026-12-10T00:00:00Z","created_at":"2026-12-10T00:00:00Z","model_title":"Qwen3 8B","model_quantization":"Q4_K_M","model_publisher":"Qwen"}]`)
		case "/rest/v1/public_benchmark_svgs":
			wr(`[{"submission_id":202,"case_id":"pelican-bike","svg":"<svg viewBox='0 0 120 120'><circle cx='60' cy='60' r='30' fill='#2563eb'/></svg>","artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","bundle_version":"1.0.0","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":44.0,"hardware_label":"Apple M4 Max 64GB","hardware_class":"apple-m4-max-64gb","submitter_login":"alice","verified_at":"2026-12-10T00:00:00Z","model_title":"Qwen3 8B","model_quantization":"Q4_K_M"}]`)
		case "/rest/v1/public_user_profiles":
			wr(`[{"github_login":"alice","display_name":%q,"bio":%q,"created_at":"2026-10-01T00:00:00Z"}]`, st.profileName, st.profileBio)
		case "/rest/v1/rpc/ensure_my_profile", "/rest/v1/user_profiles":
			if r.Method == http.MethodPatch {
				st.profileName, st.profileBio = bm["display_name"], bm["bio"]
			}
			row := fmt.Sprintf(`{"id":1,"user_id":"id-alice","github_login":"alice","display_name":%q,"bio":%q,"trust_level":"trusted"}`, st.profileName, st.profileBio)
			wr("%s", pick(r.Method == http.MethodPatch, "["+row+"]", row))
		case "/rest/v1/benchmark_submissions":
			if r.Method == http.MethodPatch {
				st.subVis, st.subNote = bm["visibility"], bm["note"]
				wr(`[{"id":77,"visibility":%q,"note":%q,"status":%q}]`, st.subVis, st.subNote, st.subStatus)
				return
			}
			wr("%s", pick(st.subDeleted, "[]", fmt.Sprintf(`[{"id":77,"artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":54.2,"passed":9,"total":10,"pass_rate":0.9,"hardware_label":"Apple M4 Max 64GB","hardware_class":"apple-m4-max-64gb","visibility":%q,"note":%q,"status":%q,"created_at":"2026-12-10T00:00:00Z"}]`, st.subVis, st.subNote, st.subStatus)))
		case "/rest/v1/rpc/withdraw_submission":
			st.subStatus = "withdrawn"
			w.WriteHeader(http.StatusNoContent)
		case "/rest/v1/rpc/delete_withdrawn_submission":
			st.subDeleted = true
			wr(`true`)
		case "/rest/v1/feedback_tickets":
			wr("%s", pick(st.fbDeleted, "[]", fmt.Sprintf(`[{"id":42,"source":"studio","category":"feature","title":"Built-in leaderboard request","description":"Show leaderboard directly inside Studio","status":%q,"admin_reply":"Shipped in this build!","diagnostics":{"os":"darwin"},"created_at":"2026-12-10T00:00:00Z","updated_at":"2026-12-10T00:00:00Z"}]`, st.fbStatus)))
		case "/rest/v1/rpc/close_my_feedback_ticket":
			st.fbStatus = "closed"
			w.WriteHeader(http.StatusNoContent)
		case "/functions/v1/inferyard-feedback":
			if r.Method == http.MethodDelete && r.URL.Query().Get("id") == "42" {
				st.fbDeleted = true
				wr(`{"outcome":"deleted","ticket_id":42}`)
				return
			}
			var p community.FeedbackPayload
			_ = json.NewDecoder(r.Body).Decode(&p)
			st.ua, st.auth, st.ak, st.lastFB = r.Header.Get("User-Agent"), r.Header.Get("Authorization"), r.Header.Get("apikey"), &p
			w.WriteHeader(http.StatusCreated)
			wr(`{"outcome":"created","ticket_id":42,"status":"open","workspace_url":"https://evolocal.ai/me#feedback-42"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

func t4MakePNG(w, h int) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)))
	return buf.Bytes()
}

func TestCommunityShareProjectionAndSubmission(t *testing.T) {
	t.Run("gating_projection_gpu_backfill_and_tamper", func(t *testing.T) {
		t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
		t4SignInSharer(t, "alex")
		runDir := t4WriteSealedRun(t, "phase2.v2", "", nil)
		run := core.ReportRun{Source: inferyard.StudioSource{RunID: "run-1", Path: runDir}, Model: "SmolLM2 135M Instruct", Facets: inferyard.StudioFacets{BundleLabel: "zh-core-v3 · 3.1.0"}, Profile: inferyard.StudioProfile{Engine: inferyard.StudioEngine{Adapter: "llama_cpp", Backend: "metal", Family: ptr("llama-cpp")}, Machine: inferyard.StudioMachine{CPU: ptr("Apple M4 Max"), MemoryTotalBytes: ptr(int64(64) << 30)}}, Dashboard: inferyard.StudioDashboard{Quality: inferyard.StudioQuality{StudioCounts: inferyard.StudioCounts{Numerator: ptr(int64(9)), Denominator: ptr(int64(10))}, Complete: true}, Throughput: &inferyard.StudioThroughput{DecodeTokensPerSecond: ptr(78.4)}}}
		for i, ref := range [3]string{runDir, "remote://node-1/rep-1", runDir} {
			run.Diagnostic = i == 2
			tt := testUI(func() { readyState("reports").renderReportCommunityShare(ui.Column(), ref, &run) }, 700, 300)
			tt.Frame()
			_, found := tt.Find(tr("reports.community.share_button"))
			tt.Close()
			if found != (i == 0) {
				t.Fatalf("share button[%d] visible=%v", i, found)
			}
		}
		run.Diagnostic = false
		p, err := buildSubmissionFromReportRun(runDir, run, "anonymous", strings.Repeat("😀", 145))
		incRun, winRun := run, run
		incRun.Source.Path, incRun.Facets.BundleLabel, incRun.Dashboard.Quality.Complete, winRun.Source.Path = t4WriteSealedRun(t, "", "", nil), "zh-smoke-v3 · 3.0.0", false, t4WriteSealedRun(t, "", `C:\Users\alice\Models\SmolLM2-135M-Instruct-Q4_K_M.gguf`, nil)
		ip, errI := buildSubmissionFromReportRun(incRun.Source.Path, incRun, "public", "")
		wp, errW := buildSubmissionFromReportRun(winRun.Source.Path, winRun, "public", "")
		uid, uconf := resolveCatalogBindingForRun([]string{`C:\Users\alice\Models\custom-local.gguf`})
		writeTestFile(t, filepath.Join(runDir, "events.jsonl"), []byte("tampered\n"))
		_, errTamper := buildSubmissionFromReportRun(runDir, run, "public", "")
		checkGPU := func(cpu, be, obsGPU string, runGPU *string, want string) {
			d, r := t4WriteSealedRun(t, "phase2.v3", "", map[string]any{"cpu_model": cpu, "memory_total_bytes": int64(64) << 30, "gpu": map[string]any{"backend": be, "devices": []any{map[string]any{"name": obsGPU}}}}), run
			r.Source.Path, r.Profile.Engine.Backend, r.Profile.Machine = d, be, inferyard.StudioMachine{CPU: ptr(cpu), GPU: runGPU, MemoryTotalBytes: ptr(int64(64) << 30)}
			if out, e := buildSubmissionFromReportRun(d, r, "public", ""); e != nil || out.HardwareLabel != want {
				t.Fatalf("gpu projection got=%q want=%q err=%v", out.HardwareLabel, want, e)
			}
		}
		checkGPU("Intel Core i9-14900K", "cuda", "NVIDIA GeForce RTX 4090", ptr("NVIDIA GeForce RTX 5090"), "NVIDIA GeForce RTX 5090 · Intel Core i9-14900K · 64GB")
		checkGPU("Intel Core i9-14900K", "cuda", "NVIDIA GeForce RTX 4090", nil, "NVIDIA GeForce RTX 4090 · Intel Core i9-14900K · 64GB")
		checkGPU("Apple M4 Max", "metal", "Apple M4 Max", ptr("Apple M4 Max"), "Apple M4 Max · 64GB")
		if err != nil || p.Suite != "zh-core" || p.ArtifactID != "model-smollm2-135m" || p.ModelSourceRef != "SmolLM2-135M-Instruct-Q4_K_M.gguf" || p.ScorerVersion != "phase2.v2" ||
			p.Visibility != "anonymous" || !utf8.ValidString(p.Note) || len(utf16.Encode([]rune(p.Note))) > 280 || errI != nil || ip.ScorerVersion != "phase2.v1" || ip.PassRate != nil ||
			errW != nil || wp.ArtifactID != "model-smollm2-135m" || wp.ModelSourceRef != "SmolLM2-135M-Instruct-Q4_K_M.gguf" || uid != "custom-local" || uconf != "unmatched_local" || errTamper == nil {
			t.Fatalf("projection checks failed: p=%+v ip=%+v wp=%+v", p, ip, wp)
		}
	})
	t.Run("retry_duplicate_isolation_and_path_guards", func(t *testing.T) {
		reqs, attempt := make(chan community.SubmissionPayload, 4), atomic.Int32{}
		srv, _ := t4MockCommunityServer(t, func(w http.ResponseWriter, r *http.Request) bool {
			var body community.SubmissionPayload
			_ = json.NewDecoder(r.Body).Decode(&body)
			reqs <- body
			i := min(int(attempt.Add(1))-1, 2)
			w.WriteHeader([3]int{http.StatusTooManyRequests, 200, 200}[i])
			_, _ = w.Write([]byte([3]string{`{"error":"rate_limit_exceeded"}`, `{"outcome":"duplicate","submission_id":8,"status":"approved","visibility":"public"}`, `{"outcome":"created","submission_id":9,"status":"pending","visibility":"public"}`}[i]))
			return true
		})
		s, pending := t4CommunityEnv(t, "reports", srv.URL, 16)
		idx, _ := inferyard.ParseStudioReport(reportFixture(t))
		r0 := &idx.Runs[0]
		r0.Source, r0.Model, r0.Profile.Title, r0.Facets.BundleLabel, r0.Profile.Machine.CPU, r0.Profile.Engine.Family, r0.ContextSize = core.ReportSource{RunID: "run-01", Path: t4WriteSealedRun(t, "phase2.v2", "", nil)}, "SmolLM2 135M Instruct", ptr("SmolLM2 Q4"), "zh-core-v3 · 3.1.0", ptr("Apple M4"), ptr("llama-cpp"), ptr(int64(8192))
		r1 := *r0
		r1.Source.Path, r1.Source.RunID, r1.Facets.BundleLabel = t4WriteSealedRun(t, "", "", nil), "run-02", "zh-smoke-v3 · 3.0.0"
		idx.Runs, s.openedReport = append(idx.Runs, r1), &reportViewState{reference: "20261212-zh-core", index: &idx}
		t4SignInSharer(t, "alex-lab")
		tt := renderThemed(s.view, 1180, 820)
		defer tt.Close()
		settleFrames(tt)
		click(t, tt, tr("reports.community.visibility_anonymous"))
		overlayClickSettle(t, tt, tr("reports.community.add_note"))
		tt.Type("Metal · 8K")
		settleFrames(tt)
		requireFind(t, tt, "10 / 280")
		t4Wait(t, tt, pending, tr("reports.community.share_button"), nil)
		requireTexts(t, tt, tr("reports.community.error_limit"), "10 / 280")
		requireNoTexts(t, tt, "rate_limit_exceeded")
		t4Wait(t, tt, pending, tr("reports.community.retry"), nil)
		requireTexts(t, tt, tr("reports.community.status_duplicate"), tr("reports.community.approved"))
		if b1, b2 := <-reqs, <-reqs; b1.Visibility != "anonymous" || b1.Note != "Metal · 8K" || b2.Visibility != "anonymous" || b2.Note != "Metal · 8K" {
			t.Fatalf("lost draft on retry: %+v / %+v", b1, b2)
		}
		push, done := tr("reports.community.share_button"), tr("reports.community.status_created")
		overlayClickSettle(t, tt, tr("reports.detail.next_run"))
		click(t, tt, push)
		t4Wait(t, tt, pending, tr("reports.detail.prev_run"), nil)
		requireNoTexts(t, tt, done)
		overlayClickSettle(t, tt, tr("reports.detail.next_run"))
		requireFind(t, tt, done)
		t4SignInSharer(t, "other-user")
		settleFrames(tt)
		requireTexts(t, tt, push, trf("reports.community.public_attribution", "login", "other-user"))
		requireNoTexts(t, tt, done)
		svc, rawDir := reportFixtureService(t)
		s.service = svc
		dir, _ := filepath.EvalSymlinks(rawDir)
		symDir, chk := t.TempDir(), idx.Runs[0]
		_ = os.Symlink(r1.Source.Path, filepath.Join(symDir, "link"))
		chk.Source.Path = r0.Source.Path
		otherSHA, _ := community.ManifestSHA256(r1.Source.Path)
		resolveOK := s.resolveLocalRunDirForReport(filepath.Base(dir), core.ReportRun{Source: core.ReportSource{Path: "run-01"}}) == filepath.Join(dir, "run-01") &&
			s.resolveLocalRunDirForReport(dir, core.ReportRun{Source: core.ReportSource{Path: "../escape"}}) == "" &&
			s.resolveLocalRunDirForReport(symDir, core.ReportRun{Source: core.ReportSource{Path: "link"}}) == ""
		if _, prob := (&shareSource{dir: chk.Source.Path, reportRun: &chk}).submit(t.Context(), shareKey{project: community.SupabaseURL(), userID: "alex", manifest: otherSHA}, "public", ""); !resolveOK || prob != "reports.community.error_changed" {
			t.Fatalf("path/manifest checks failed: resolve=%v prob=%q", resolveOK, prob)
		}
	})
}

func TestLeaderboardLayoutTabsAndPublicUser(t *testing.T) {
	t.Run("toolbar_columns_and_font_tiers", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s := readyState("leaderboard")
		s.ctx = t.Context()
		lb := s.ensureLeaderboardInited()
		lb.officialLoaded = true
		for i := range 3 {
			lb.officialRows = append(lb.officialRows, leaderboardRow{Key: fmt.Sprintf("m-%d", i), ArtifactID: "qwen4-35b", ModelTitle: "Qwen4-35B-A3B-Distilled", Quantization: "Q4_K_M", Engine: "llama-cpp", Backend: "metal", HardwareLabel: "Apple M5 Pro 64GB", Suite: "zh-core", BundleVersion: "3.1.0", ReasoningMode: leaderboardReasonOn, Passed: ptr(120 - i), Total: ptr(120), PassRate: ptr(float64(120-i) / 120.0), SpeedTPS: ptr(152.4 - float64(i)), SpeedRange: "148-156", PeakMemBytes: ptr(int64(38976828211)), LatencyP50Ms: ptr(2630.0)})
		}
		lb.officialRows = append(lb.officialRows, leaderboardRow{Key: "s-0", ArtifactID: "qwen4-27b", ModelTitle: "Qwen4-27B", Quantization: "IQ4_XS", Engine: "llama-cpp", Backend: "cpu", HardwareLabel: "Intel Core i7-1255U + 38.8 GiB RAM", Suite: "zh-core", BundleVersion: "3.1.0", ReasoningMode: leaderboardReasonOn, Passed: ptr(114), Total: ptr(120), PassRate: ptr(0.95), SpeedTPS: ptr(6.0), PeakMemBytes: ptr(int64(25232932864)), LatencyP50Ms: ptr(34370.0), Submitter: "alice"})
		var overflow bool
		tt := renderThemed(func() {
			s.leaderboardView()
			th := studioThemeFor(false)
			for _, fs := range [2]float32{th.FontSize, 14} {
				th.FontSize = fs
				ui.Themed(th).Children(func() {
					tok, smM, lay, compact := design.TokensOf(), design.TactileButtonMetricsFor(design.SizeSM), computeLeaderboardTableLayout(1280, true, true), computeLeaderboardTableLayout(640, true, true)
					ws := [6]float32{cachedMeasureTextWidth("100.0% (120/120)", tok.Type.Caption, 600, true), cachedMeasureTextWidth("10/10 · 100%", tok.Type.Caption, 600, true), cachedMeasureTextWidth("152.4 tok/s (148-156)", tok.Type.Caption, 600, true), cachedMeasureTextWidth("128.4 GiB", tok.Type.Caption, 600, true), cachedMeasureTextWidth("123.45 s", tok.Type.Caption, 600, true), cachedMeasureTextWidth(trf("community.leaderboard.group.expand", "count", 27), smM.LabelSize, 600, false) + tactileButtonHorizontalChrome(design.ButtonGhost, smM)}
					for i, col := range [6]float32{lay.passW, lay.osW, lay.speedW, lay.memW, lay.latW, lay.toggleW} {
						overflow = overflow || lay.compact || !compact.compact || ws[i] > col
					}
				})
			}
		}, 1329, 812)
		defer tt.Close()
		settleFrames(tt)
		midY := func(r ui.Rect) float64 { return float64(r.Y + r.H/2) }
		searchB, sortB := requireFind(t, tt, tr("community.leaderboard.search_placeholder")), requireFind(t, tt, tr("community.leaderboard.filter.sort"))
		for _, key := range [4]string{"community.leaderboard.filter.suite", "community.leaderboard.filter.sort", "community.leaderboard.sort.desc", "common.filters"} {
			if box := requireFind(t, tt, tr(key)); math.Abs(float64(box.H-sortB.H)) > 2 || math.Abs(midY(box)-midY(searchB)) > 1.5 {
				t.Fatalf("toolbar %s misaligned", key)
			}
		}
		lp, sp, lm, sm := requireFind(t, tt, "100.0% (120/120)"), requireFind(t, tt, "95.0% (114/120)"), requireFind(t, tt, "36.3 GiB"), requireFind(t, tt, "23.5 GiB")
		hwB, subB := requireFind(t, tt, "Intel Core i7-1255U + 38.8 GiB RAM"), requireFind(t, tt, "@alice")
		requireFind(t, tt, "152.4 tok/s (148-156)")
		overlayClickSettle(t, tt, tr("community.leaderboard.sort.desc"))
		ascB := requireRole(t, tt, ui.RoleButton, tr("community.leaderboard.sort.asc")).Bounds
		overlayClickSettle(t, tt, tr("common.filters"))
		requireTexts(t, tt, tr("community.leaderboard.filter.hardware"), tr("community.leaderboard.filter.reasoning"), tr("community.leaderboard.filter.group"))
		if overflow || !lb.filters.SortAsc || math.Abs(midY(ascB)-midY(sortB)) > 1.5 || math.Abs(float64((lp.X+lp.W)-(sp.X+sp.W))) > 1.5 || math.Abs(float64((lm.X+lm.W)-(sm.X+sm.W))) > 1.5 || subB.H >= 26 || math.Abs(midY(subB)-midY(hwB)) > 2.5 {
			t.Fatalf("leaderboard layout/alignment failed: overflow=%v", overflow)
		}
	})
	t.Run("tabs_pelican_filter_reconcile_and_public_user", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		releaseSlow, slowAlice := make(chan struct{}), atomic.Bool{}
		srv, _ := t4MockCommunityServer(t, func(w http.ResponseWriter, r *http.Request) bool {
			if slowAlice.Load() && strings.Contains(r.URL.RawQuery, "alice") {
				<-releaseSlow
			}
			if r.URL.Path == "/rest/v1/public_user_profiles" && strings.Contains(r.URL.RawQuery, "bob") {
				_, _ = w.Write([]byte(`[{"github_login":"bob","display_name":"Bob Real","bio":"B"}]`))
				return true
			}
			return false
		})
		s, pending := t4CommunityEnv(t, "benchmarks", srv.URL, 16)
		lb, pu, tt := &s.community.leaderboard, &s.community.publicUser, renderThemed(s.view, 1240, 860)
		defer tt.Close()
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("shell.nav.leaderboard"))
		t4Wait(t, tt, pending, tr("community.leaderboard.tab.aggregates"), func() bool { return lb.publicLoaded && !lb.publicFetching })
		requireTexts(t, tt, "52.4 tok/s")
		lb.filters.Engine, lb.filters.Query = "nonexistent-engine", "@alice"
		overlayClickSettle(t, tt, tr("community.leaderboard.tab.submissions"))
		requireTexts(t, tt, "Qwen3 8B", "@alice")
		t4Wait(t, tt, pending, "@alice", func() bool { return pu.loadedLogin == "alice" && !pu.loading })
		requireTexts(t, tt, "Alice Dev", "Runs local models on Mac Studio")
		overlayClickSettle(t, tt, tr("community.public_user.back_leaderboard"))
		t4Wait(t, tt, pending, tr("community.leaderboard.tab.pelican"), func() bool { return lb.pelicanLoaded && !lb.pelicanFetching })
		lb.pelicanQuery = "@alice"
		settleFrames(tt)
		openBefore := len(keepWhere(tt.AccessAll(), func(a ui.AccessInfo) bool { return a.Name == tr("community.action.open_in_browser") }))
		overlayClickSettle(t, tt, trf("community.pelican.preview_aria", "model", "Qwen3 8B"))
		extra := len(keepWhere(tt.AccessAll(), func(a ui.AccessInfo) bool { return a.Name == tr("community.action.open_in_browser") })) > openBefore
		overlayClickSettle(t, tt, tr("community.pelican.copy_svg"))
		clip := tt.Clipboard()
		lb.lightboxOpen, pu.loadedLogin = false, ""
		slowAlice.Store(true)
		s.openPublicUserProfile("alice", "leaderboard")
		s.notify()
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("community.public_user.back_leaderboard"))
		resetOK := !pu.loading && pu.login == ""
		close(releaseSlow)
		s.openPublicUserProfile("bob", "leaderboard")
		s.notify()
		t4Wait(t, tt, pending, "", func() bool { return pu.loadedLogin == "bob" && !pu.loading })
		requireTexts(t, tt, "Bob Real")
		if lb.filters.Engine != "" || extra || !strings.Contains(clip, "<svg") || !resetOK {
			t.Fatalf("leaderboard tabs/pelican/publicUser failed: extra=%v reset=%v", extra, resetOK)
		}
	})
}

func TestMySpaceManagementIsolationAndAttachments(t *testing.T) {
	t.Run("crud_isolation_and_invalidation", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		releaseProfile, blocked := make(chan struct{}), make(chan struct{}, 4)
		closeRel := sync.OnceFunc(func() { close(releaseProfile) })
		defer closeRel()
		var blockProfile, freshSub atomic.Bool
		srv, st := t4MockCommunityServer(t, func(w http.ResponseWriter, r *http.Request) bool {
			isBob := strings.Contains(r.Header.Get("Authorization"), "test-bob")
			if r.URL.Path == "/rest/v1/rpc/ensure_my_profile" {
				if blockProfile.Load() {
					blocked <- struct{}{}
					<-releaseProfile
				}
				if isBob {
					_, _ = w.Write([]byte(`{"id":2,"user_id":"id-bob","github_login":"bob","display_name":"Bob","bio":"Bob bio","trust_level":"trusted"}`))
					return true
				}
			} else if r.URL.Path == "/rest/v1/benchmark_submissions" && r.Method == http.MethodGet && (isBob || freshSub.Load()) {
				_, _ = w.Write([]byte(pick(isBob, `[]`, `[{"id":99,"artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","visibility":"public","note":"Freshly shared run","status":"approved"}]`)))
				return true
			}
			return false
		})
		s, pending := t4CommunityEnv(t, "space", srv.URL, 16)
		sp, tt := &s.community.space, renderThemed(s.view, 1240, 860)
		defer tt.Close()
		settleFrames(tt)
		confirm := func(key string, cond func() bool) {
			overlayClickSettle(t, tt, tr(key))
			t4Wait(t, tt, pending, tr(key), cond)
		}
		requireTexts(t, tt, tr("community.space.signed_out.title"), tr("settings.community.sign_in"))
		t4SignInSharer(t, "alice")
		s.navigateTo("overview", "")
		settleFrames(tt)
		t4Wait(t, tt, pending, "@alice · "+tr("shell.account.workspace_hint"), func() bool { return sp.loadedForUserID == "id-alice" && !sp.loading })
		requireTexts(t, tt, "Alice Dev", "Metal default preset")
		overlayClickSettle(t, tt, tr("community.space.profile.edit"))
		sp.draftDisplayName, sp.draftBio = "Alice Renamed", "Updated bio"
		t4Wait(t, tt, pending, tr("community.space.profile.save"), func() bool { return !sp.editingProfile && !sp.savingProfile })
		requireTexts(t, tt, "Alice Renamed", "Updated bio")
		overlayClickSettle(t, tt, tr("community.space.submissions.edit"))
		sp.draftSubVis, sp.draftSubNote = "anonymous", "Edited note"
		t4Wait(t, tt, pending, tr("community.space.profile.save"), func() bool { return sp.editSubID == 0 && sp.savingSubID == 0 })
		confirm("community.space.submissions.withdraw", func() bool {
			return len(sp.submissions) == 1 && sp.submissions[0].Status == "withdrawn" && sp.busySubID == 0
		})
		confirm("community.space.submissions.delete", func() bool { return len(sp.submissions) == 0 && sp.busySubID == 0 })
		overlayClickSettle(t, tt, trf("community.space.tab.feedback", "count", 1))
		requireTexts(t, tt, "Built-in leaderboard request", "Shipped in this build!")
		t4Wait(t, tt, pending, tr("community.space.feedback.close"), func() bool { return len(sp.tickets) == 1 && sp.tickets[0].Status == "closed" && sp.busyTicketID == 0 })
		confirm("community.space.feedback.delete", func() bool { return len(sp.tickets) == 0 && sp.busyTicketID == 0 })
		sp.profile, sp.loadedForUserID = nil, ""
		blockProfile.Store(true)
		s.openMySpace(spaceTabSubmissions, 0)
		settleFrames(tt)
		<-blocked
		_ = tt.Click(tr("community.space.profile.edit"))
		editGuardOK := !sp.editingProfile
		blockProfile.Store(false)
		freshSub.Store(true)
		s.invalidateSpaceCache("id-alice")
		s.openMySpace(spaceTabSubmissions, 0)
		t4Wait(t, tt, pending, "", func() bool { return len(sp.submissions) == 1 && !sp.loading })
		requireTexts(t, tt, "Freshly shared run")
		closeRel()
		drainUpdates(t, pending, 1)
		overlayClickSettle(t, tt, tr("community.space.profile.edit"))
		sp.draftBio = "Alice draft"
		t4SignInSharer(t, "bob")
		settleFrames(tt)
		t4Wait(t, tt, pending, "", func() bool { return sp.loadedForUserID == "id-bob" && !sp.loading })
		bobIsolated := !sp.editingProfile && sp.draftBio == "" && len(sp.submissions) == 0
		overlayClickSettle(t, tt, tr("settings.community.sign_out"))
		st.mu.Lock()
		okCRUD := st.subVis == "anonymous" && st.subNote == "Edited note" && st.subDeleted && st.fbDeleted
		st.mu.Unlock()
		if !okCRUD || !editGuardOK || !bobIsolated || sp.profile != nil {
			t.Fatalf("MySpace CRUD/isolation failed: crud=%v guard=%v bob=%v", okCRUD, editGuardOK, bobIsolated)
		}
	})
	t.Run("attachments_lazy_retry_throttle_cap_and_prune", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		pngImg, totalTickets, perTicket := t4MakePNG(64, 48), 21, 3
		ticketsJSON := make([]map[string]any, totalTickets)
		for i := range totalTickets {
			var atts [3]map[string]any
			for j := range perTicket {
				atts[j] = map[string]any{"path": fmt.Sprintf("id-alice/%d/shot-%d.png", i+1, j+1), "filename": fmt.Sprintf("t%d-s%d.png", i+1, j+1), "content_type": "image/png", "size_bytes": len(pngImg), "width": 64, "height": 48}
			}
			ticketsJSON[i] = map[string]any{"id": i + 1, "source": "studio", "category": "bug", "title": fmt.Sprintf("Ticket #%d", i+1), "status": "open", "attachments": atts[:], "created_at": "2026-12-10T00:00:00Z", "updated_at": "2026-12-10T00:00:00Z"}
		}
		var firstCalls, retryCalls, totalCalls, inFlight, maxInFlight, waveCount atomic.Int32
		gateOnce, firstWaveReady := make(chan struct{}), make(chan struct{})
		srv, _ := t4MockCommunityServer(t, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/rest/v1/feedback_tickets" {
				_ = json.NewEncoder(w).Encode(ticketsJSON)
				return true
			}
			if !strings.HasPrefix(r.URL.Path, "/storage/v1/object/authenticated/feedback-attachments/") {
				return false
			}
			if cur := inFlight.Add(1); cur > maxInFlight.Load() {
				maxInFlight.Store(cur)
			}
			totalCalls.Add(1)
			if n := waveCount.Add(1); n <= int32(spaceAttachmentMaxConcurrent) {
				if n == int32(spaceAttachmentMaxConcurrent) {
					close(firstWaveReady)
				}
				<-gateOnce
			}
			inFlight.Add(-1)
			if strings.HasSuffix(r.URL.Path, "/1/shot-1.png") {
				firstCalls.Add(1)
			} else if strings.HasSuffix(r.URL.Path, "/1/shot-2.png") && retryCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return true
			}
			_, _ = w.Write(pngImg)
			return true
		})
		s, pending := t4CommunityEnv(t, "space", srv.URL, 256)
		sp, tt := &s.community.space, renderThemed(s.view, 1200, 2600)
		defer tt.Close()
		t4SignInSharer(t, "alice")
		s.openMySpace(spaceTabFeedback, 0)
		settleFrames(tt)
		t4Wait(t, tt, pending, "", func() bool { return len(sp.tickets) == totalTickets })
		<-firstWaveReady
		gatedInFlight := int(inFlight.Load())
		close(gateOnce)
		idle := func() bool { return sp.attachmentInFlight == 0 && len(sp.attachmentQueue) == 0 }
		cachedOK := func(k string) bool {
			e := sp.attachmentCache[k]
			return e != nil && !e.loading && !e.failed && e.thumb != nil
		}
		t4Wait(t, tt, pending, "", func() bool { return idle() && int(totalCalls.Load()) >= spaceAttachmentAutoLoadTicketLimit*perTicket })
		initOK := firstCalls.Load() == 1 && sp.attachmentCache["id-alice/1/shot-2.png"].failed
		t4Wait(t, tt, pending, tr("common.retry"), func() bool { return cachedOK("id-alice/1/shot-2.png") })
		overlayClickSettle(t, tt, trf("feedback.attachments.preview_aria", "name", "t1-s1.png"))
		requireTexts(t, tt, "t1-s1.png", "1 / 3")
		overlayClickSettle(t, tt, tr("feedback.attachments.next"))
		requireTexts(t, tt, "t1-s2.png", "2 / 3")
		hasBitmap := len(s.imageLightbox.items) > 0 && s.imageLightbox.items[0].Bitmap != nil
		tt.Key(0, ui.KeyEscape)
		settleFrames(tt)
		t4Wait(t, tt, pending, trf("community.space.feedback.show_attachments", "count", perTicket), func() bool { return idle() && cachedOK("id-alice/7/shot-3.png") })
		for id := spaceAttachmentAutoLoadTicketLimit + 2; id <= totalTickets; id++ {
			markSpaceTicketAttachmentsLoaded(sp, int64(id))
		}
		s.notify()
		settleFrames(tt)
		t4Wait(t, tt, pending, "", idle)
		capOK := len(sp.attachmentCache) <= spaceAttachmentCacheMax && int(maxInFlight.Load()) <= spaceAttachmentMaxConcurrent
		s.signOutCommunity()
		settleFrames(tt)
		c := &spaceUIState{attachmentCache: map[string]*spaceAttachmentCacheEntry{}}
		for i := range spaceAttachmentCacheMax {
			k := fmt.Sprintf("k-%d", i)
			c.attachmentCache[k], c.attachmentCacheOrder = &spaceAttachmentCacheEntry{loading: true}, append(c.attachmentCacheOrder, k)
		}
		allLoadingBlocked := !pruneSpaceAttachmentCache(c)
		c.attachmentCache["k-2"].loading = false
		if !initOK || gatedInFlight != spaceAttachmentMaxConcurrent || !capOK || !hasBitmap || s.imageLightbox.items != nil || len(sp.attachmentCache) != 0 ||
			!allLoadingBlocked || !pruneSpaceAttachmentCache(c) || c.attachmentCache["k-2"] != nil || c.attachmentCache["k-0"] == nil {
			t.Fatalf("attachments throttle/cap/GC/prune failed: init=%v gated=%d cap=%v bmp=%v", initOK, gatedInFlight, capOK, hasBitmap)
		}
	})
}

func TestFeedbackDialogContextSourcesAndAttachments(t *testing.T) {
	t.Run("banner_typing_attachments_submit_and_auth_switch", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		pngPath, dropPath := filepath.Join(t.TempDir(), "picked.png"), filepath.Join(t.TempDir(), "dropped.png")
		writeTestFile(t, pngPath, t4MakePNG(64, 48))
		writeTestFile(t, dropPath, t4MakePNG(80, 60))
		gotCT, gotTitle, gotFiles := "", "", 0
		srv, st := t4MockCommunityServer(t, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/functions/v1/inferyard-feedback" || !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data;") {
				return false
			}
			gotCT = r.Header.Get("Content-Type")
			_ = r.ParseMultipartForm(4 << 20)
			var p community.FeedbackPayload
			_ = json.Unmarshal([]byte(r.FormValue("payload")), &p)
			gotTitle, gotFiles = p.Title, len(r.MultipartForm.File["screenshots"])
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":88,"status":"open","attachments_count":2}`))
			return true
		})
		s, pending, captureStarted, releaseCapture := setupFeedbackFixture(t, "services"), make(chan func(), 16), make(chan struct{}), make(chan struct{})
		t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
		t4SignInSharer(t, "alice")
		s.openDialog, s.updateWindow = func(mygo.OpenDialogOptions) ([]string, error) { return []string{pngPath}, nil }, func(fn func()) { pending <- fn }
		s.captureWindow = func() ([]byte, error) { close(captureStarted); <-releaseCapture; return t4MakePNG(128, 72), nil }
		s.engineState = core.EngineState{State: "failed", LogPath: "/Users/alice/logs/engine.log", Error: &core.ApiError{Code: "engine_start_failed", Message: "Failed loading /Users/alice/models/qwen.gguf with --api-key=secret123", Limitations: []string{"context_budget_exceeded"}, Details: map[string]any{"log_tail": "open /Users/alice/.inferyard/model.gguf failed Bearer sk-abcdefgh1234"}}}
		tt := renderThemed(s.view, 1120, 820)
		defer tt.Close()
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("feedback.action.report_issue"))
		overlayClickSettle(t, tt, tr("feedback.preview.toggle"))
		redactedOK := s.feedbackDialog.open && s.feedbackDialog.errorCode == "engine_start_failed" && !strings.Contains(s.feedbackDialog.title, "alice") && !strings.Contains(s.feedbackDialog.title, "secret123") &&
			strings.Contains(s.feedbackDialog.diagnosticsJSON, "~/") && !strings.Contains(s.feedbackDialog.diagnosticsJSON, "alice") && !strings.Contains(s.feedbackDialog.diagnosticsJSON, "sk-abcdefgh1234")
		requireFind(t, tt, s.feedbackDialog.diagnosticsJSON)
		s.closeFeedbackDialog()
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		s.selected, s.engineState = "overview", core.EngineState{}
		openGen := func() { s.openFeedbackDialogGeneral(); s.notify(); settleFrames(tt) }
		openGen()
		for i, lbl := range [2]string{tr("feedback.field.title"), tr("feedback.field.description")} {
			txt, maxR := [2]string{"Crash", "Steps"}[i], [2]int{community.MaxFeedbackTitleRunes, community.MaxFeedbackDescriptionRunes}[i]
			clickTextField(t, tt, lbl)
			tt.Frame()
			rev0 := s.revSig().Peek()
			for _, r := range txt {
				tt.Type(string(r))
				tt.Frame()
				if !tt.Focused(lbl) || s.revSig().Peek() != rev0 {
					t.Fatalf("%s typing broke focus/rev", lbl)
				}
			}
			requireFind(t, tt, fmt.Sprintf("%d / %d", len(txt), maxR))
		}
		s.refreshing = true
		settleFrames(tt)
		tt.Type(" ok")
		ownedOK := len(tt.OwnedWrites()) == 0
		overlayClickSettle(t, tt, tr("feedback.category.feature"))
		overlayClickSettle(t, tt, tr("feedback.field.include_diagnostics"))
		noDiag := s.feedbackDialog.buildPayload().Diagnostics == nil
		overlayClickSettle(t, tt, tr("feedback.field.include_diagnostics"))
		t4Wait(t, tt, pending, tr("feedback.action.submit"), nil)
		requireTexts(t, tt, tr("feedback.receipt.title"), "#42", tr("feedback.receipt.open_space"))
		t4Wait(t, tt, pending, tr("feedback.receipt.open_space"), func() bool { return s.community.space.loadedForUserID == "id-alice" && !s.community.space.loading })
		receiptOK := !s.feedbackDialog.open && canonicalPageID(s.selected) == "space" && s.community.space.tab == spaceTabFeedback && s.community.space.highlightTicketID == 42
		overlayClickSettle(t, tt, tr("feedback.action.sidebar"))
		tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, t4MakePNG(40, 30)))))
		tt.Key(ui.Cmd, ui.KeyV)
		t4Wait(t, tt, pending, tr("feedback.attachments.add"), nil)
		dropped := tt.DropFiles(requireFind(t, tt, tr("feedback.dialog.title")).Center(), dropPath)
		settleFrames(tt)
		requireFind(t, tt, "3 / 3")
		clickTextField(t, tt, tr("feedback.field.title"))
		tt.SetClipboard("Render glitch")
		tt.Command("paste")
		settleFrames(tt)
		overlayClickSettle(t, tt, trf("feedback.attachments.preview_aria", "name", "picked.png"))
		overlayClickSettle(t, tt, tr("feedback.attachments.next"))
		tt.Key(0, ui.KeyEscape)
		settleFrames(tt)
		overlayClickSettle(t, tt, trf("feedback.attachments.remove_aria", "name", "dropped.png"))
		t4Wait(t, tt, pending, tr("feedback.action.submit"), func() bool { return !s.feedbackDialog.submitting })
		openGen()
		click(t, tt, tr("feedback.attachments.capture"))
		<-captureStarted
		settleFrames(tt)
		_, stillVisible := tt.Find(tr("feedback.field.title"))
		close(releaseCapture)
		t4Wait(t, tt, pending, "", func() bool { return !s.feedbackDialog.capturingWindow })
		webpRaw, _ := base64.StdEncoding.DecodeString("UklGRh4AAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA=")
		webpOK := s.addFeedbackAttachmentBytes("sample.webp", webpRaw) && len(s.feedbackDialog.attachments) == 2 && s.feedbackDialog.attachments[1].thumb != nil
		tt.SetClipboard("")
		overlayClickSettle(t, tt, tr("feedback.attachments.paste"))
		requireFind(t, tt, tr("feedback.attachments.error.clipboard_empty"))
		prevSub, prevCap := s.feedbackDialog.submitSeq, s.feedbackDialog.captureSeq
		s.openDraftAttachmentLightbox(0)
		waitSpace := func() { s.notify(); settleFrames(tt); t4Wait(t, tt, pending, "", func() bool { return !s.community.space.loading }) }
		t4SignInSharer(t, "bob")
		waitSpace()
		cleared := !s.feedbackDialog.open && len(s.feedbackDialog.attachments) == 0 && !s.imageLightbox.open && s.feedbackDialog.submitSeq > prevSub && s.feedbackDialog.captureSeq > prevCap
		s.signOutCommunity()
		openGen()
		t4SignInSharer(t, "alice")
		waitSpace()
		st.mu.Lock()
		fb, hdrOK := st.lastFB, st.ua == "InferYard-Studio/1" && st.auth == "Bearer test-alice" && st.ak == "pk-test"
		st.mu.Unlock()
		if !redactedOK || !noDiag || !ownedOK || fb == nil || fb.Title != "Crash" || fb.Description != "Steps ok" || fb.Category != community.FeedbackCategoryFeature || fb.HardwareLabel != "Apple M4 Max · 64GB" ||
			!hdrOK || !receiptOK || !dropped || !strings.HasPrefix(gotCT, "multipart/form-data;") || gotTitle != "Render glitch" || gotFiles != 2 || stillVisible || !webpOK || !cleared || !s.feedbackDialog.open || feedbackProblemKey(community.ErrScreenshotUploadIncomplete) != "feedback.error.upload_incomplete" {
			t.Fatalf("feedback dialog checks failed: redacted=%v owned=%v hdr=%v receipt=%v files=%d vis=%v webp=%v cleared=%v", redactedOK, ownedOK, hdrOK, receiptOK, gotFiles, stillVisible, webpOK, cleared)
		}
	})
	t.Run("scene_context_breadcrumbs_drawer_and_error_sources", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		ev := func(typ string, v any) core.Event { b, _ := json.Marshal(v); return core.Event{Type: typ, Data: b} }
		s := setupFeedbackFixture(t, "benchmarks")
		s.ready.CLI.Status, s.settings.Effective.DownloadSource, s.settings.Effective.DownloadProxy, s.settings.Effective.UseHFMirror, s.settings.Effective.HFEndpointSource = "ok", core.DownloadSourceModelScope, ptr("http://127.0.0.1:7890"), true, core.HFEndpointSourceMirrorSetting
		s.registry = core.Registry{Engines: []core.EngineAsset{{Name: "omlx-0.8.5", Family: "omlx", Kind: "local_installation", InstallMode: "managed_venv", Version: "0.8.5"}}, Models: []core.ModelAsset{{Name: "Qwen3-32B-Q4_K_M.gguf", Format: "gguf", ContextLength: ptr(int64(131072)), Available: true}}}
		s.engine, s.model, s.engineState = "omlx-0.8.5", "Qwen3-32B-Q4_K_M.gguf", core.EngineState{State: "running", Family: "omlx"}
		w := s.ensureAgentBenchWorkspace()
		w.selected, w.context, w.current = true, inferyard.AgentInteractionTier200K, &agentTask{id: "s1", stage: agentFailed, reason: "fork/exec /Volumes/TeamArea/llama: denied", apiErr: &core.ApiError{Code: "engine_start_failed"}}
		s.openFeedbackDialogGeneral()
		s.feedbackDialog.category = community.FeedbackCategoryFeature
		pf := s.feedbackDialog.buildPayload()
		pfRaw, _ := json.Marshal(pf)
		s.navigateToNow("engines", "")
		s.navigateToNow("engines", "")
		s.enqueueStatusToast("private-lab-687.local is online.")
		s.enqueueErrorToast("Failed on /Volumes/TeamArea/models")
		dlEv := ev("download.state", map[string]any{"task": core.DownloadTask{Kind: "engine_update", State: "downloading", Stage: "installing_packages"}})
		s.recordBusEventsForFeedback([]core.Event{
			ev("chat.updated", map[string]any{"text": "private prompt"}), ev("device.memory", map[string]any{"used": 123}), dlEv, dlEv,
			ev("engine.state", map[string]any{"engine": core.EngineState{Family: "omlx", State: "running"}}), ev("run.state", map[string]any{"task": core.RunTask{Kind: "agent_bench", State: "running", AgentBench: &core.AgentBenchTask{Stage: "starting_service"}}}),
			ev("service.exited", map[string]any{"notice": core.ServiceExitNotice{Hint: core.ExitHintOOM, ExitCode: ptr(137)}}),
		})
		logFile := filepath.Join(t.TempDir(), "install.log")
		writeTestFile(t, logFile, []byte("fatal: uv pip failed for /Users/alice/omlx\n"))
		dlTask := core.DownloadTask{TaskId: "dl-1", Kind: "engine_update", State: "failed", SourceUrl: "https://example.com/omlx", LogPath: &logFile, StartedAt: "2026-12-19T13:59:00Z", FinishedAt: ptr("2026-12-19T14:00:00Z"), Error: &core.ApiError{Code: "engine_upgrade_failed", Message: "fail"}}
		enr, key := s.downloadErrorForTask(dlTask)
		queued := make(chan func(), 4)
		s.downloads, s.updateWindow = []core.DownloadTask{dlTask}, func(fn func()) { queued <- fn }
		s.storeLogTail(downloadLogTailKey("dl-1", logFile), "", nil, time.Now().Add(-2*logTailRefreshInterval))
		oldAgent := core.RunTask{TaskId: "ab-old", Kind: "agent_bench", State: "failed", StartedAt: ptr("2026-12-19T01:00:00Z"), FinishedAt: ptr("2026-12-19T01:01:00Z"), AgentBench: &core.AgentBenchTask{Model: "m.gguf", Engine: "llama.cpp", AgentID: "dima", Context: 131072, Stage: "failed"}, Error: &core.ApiError{Code: "engine_start_failed"}}
		s.tasks, w.current = []core.RunTask{oldAgent}, agentBenchFromTask(oldAgent)
		s.openFeedbackDialogGeneral()
		drainUpdates(t, queued, 1)
		pBack := s.feedbackDialog.buildPayload()
		joined := strings.Join(pBack.Diagnostics.RecentEvents, "\n")
		missingBC := slices.ContainsFunc([]string{"nav: engines", "toast.error", "download: engine_update downloading installing_packages", "engine: omlx running", "run: agent_bench running starting_service", "service.exited: oom exit=137"}, func(x string) bool { return !strings.Contains(joined, x) })
		s.downloads = append([]core.DownloadTask{{TaskId: "dl-ok", Kind: "engine_update", State: "done", SourceUrl: "https://example.com/omlx", StartedAt: "2026-12-19T14:14:00Z", FinishedAt: ptr("2026-12-19T14:15:00Z")}}, s.downloads...)
		s.tasks, w.current = nil, nil
		s.openFeedbackDialogGeneral()
		if missingBC || pf.ErrorCode != "" || pf.Diagnostics.Context["subtab"] != "agent_bench" || pf.Diagnostics.Context["agent_block_reason"] == "" || pf.Diagnostics.Context["agent_task_reason"] != nil || strings.Contains(string(pfRaw), "/Volumes/TeamArea") ||
			enr == nil || key != "" || !strings.Contains(stringDetail(enr.Details, "log_tail"), "uv pip failed") || dlTask.Error.Details != nil ||
			strings.Contains(joined, "private-lab-687") || strings.Contains(joined, "/Volumes/TeamArea") || strings.Contains(joined, "private prompt") ||
			pBack.ErrorCode != "engine_upgrade_failed" || !strings.Contains(pBack.Diagnostics.LogTail, "uv pip failed") || strings.Contains(pBack.Diagnostics.LogTail, "alice") || s.feedbackDialog.buildPayload().ErrorCode != "" {
			t.Fatal("local scene/breadcrumbs/error-sources failed")
		}
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		sr := setupFeedbackFixture(t, "engines")
		t4SignInSharer(t, "dev_remote")
		sr.nodes.activeID, sr.nodes.setActiveNodeFn = testWinNodeID, func(string) *core.ApiError { return nil }
		winDL := core.RemoteDownloadTask{TaskID: "rd1", Kind: "engine_update", Title: "vLLM", SourceURL: "https://example.com/vllm", State: "failed", StartedAt: "2026-12-19T14:19:00Z", FinishedAt: ptr("2026-12-19T14:20:00Z"), Error: &core.ApiError{Code: "engine_upgrade_failed", Message: "fail", Details: map[string]any{"log_tail": `connection reset C:\Users\bob\w.whl`}}}
		sr.nodes.snapshots = []core.NodeSnapshot{
			{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Mac M4 Max", OS: "darwin", Arch: "arm64", Platform: "darwin/arm64", CLIVersion: "0.9.5", Transport: core.NodeTransportLocal}, Online: true, DeviceSnapshot: sr.device},
			{Record: core.NodeRecord{NodeID: testWinNodeID, DisplayName: "Win-RTX4090", OS: "windows", Arch: "amd64", Platform: "windows/amd64", CLIVersion: "0.9.2", Transport: core.NodeTransportMTLS}, Online: true, DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("windows", "amd64", "AMD Ryzen 9 7950X", 64, "NVIDIA GeForce RTX 4090", 24, 1)}, AssetsSnapshot: core.AssetsState{Snapshot: testNodeAssetsJSON(`D:\ws\models`, []inferyard.ScannedModel{{Name: "Qwen3-8B", Format: "gguf", Available: true, ContextLength: ptr(int64(131072)), Path: `D:\ws\models\q.gguf`}}, []inferyard.ScannedEngine{{Path: `D:\ws\engines\llama-server.exe`, Family: "llama-cpp", Version: "b8512", InstallMode: "binary", Managed: ptr(true)}})}, Jobs: []core.RemoteNodeJob{{Task: core.RunTask{TaskId: "j1", Kind: "benchmark", State: "running"}}}, Downloads: []core.RemoteDownloadTask{winDL}},
			{Record: core.NodeRecord{NodeID: testCloudNodeID, DisplayName: "Lab-H100", OS: "linux", Arch: "amd64", Platform: "linux/amd64", CLIVersion: "0.9.1", Transport: core.NodeTransportMTLS}, Online: false, LastProbeErr: &core.ApiError{Code: "remote_probe_failed", Message: "Failed reaching Linux H100 agent"}, DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("linux", "amd64", "AMD EPYC 9354", 256, "NVIDIA H100 PCIe", 80, 2)}, Services: []core.EngineState{{State: "running", Family: "vllm"}}},
			{Record: core.NodeRecord{NodeID: "node-remote-unknown", DisplayName: "Unprobed-Node", Transport: core.NodeTransportMTLS}, Online: false, LastProbeErr: &core.ApiError{Code: "remote_unreachable", Message: "Agent handshake timed out"}},
		}
		sr.recordBusEventsForFeedback([]core.Event{ev("node.job.updated", map[string]any{"node_id": testWinNodeID, "job": core.RunTask{Kind: "agent_bench", State: "running", AgentBench: &core.AgentBenchTask{Stage: "running"}}})})
		ttr := renderThemed(sr.view, 1120, 820)
		defer ttr.Close()
		settleFrames(ttr)
		overlayClickSettle(t, ttr, tr("feedback.action.report_issue"))
		prd := sr.feedbackDialog.buildPayload()
		sr.closeFeedbackDialog()
		sr.nodes.snapshots[1].Downloads = nil
		openDrawer := func(id string) community.FeedbackPayload {
			sr.openNodeConfig(id)
			sr.notify()
			settleFrames(ttr)
			overlayClickSettle(t, ttr, tr("feedback.action.report_issue"))
			return sr.feedbackDialog.buildPayload()
		}
		pr := openDrawer(testCloudNodeID)
		overlayClickSettle(t, ttr, tr("feedback.field.include_diagnostics"))
		toggledOff := !sr.feedbackDialog.includeDiagnostics
		overlayClickSettle(t, ttr, tr("common.cancel"))
		pu := openDrawer("node-remote-unknown")
		sr.nodes.configOpen = false
		sr.closeFeedbackDialog()
		sr.selectViewNode(core.LocalNodeID)
		sr.recordBusEventsForFeedback([]core.Event{ev("node.service.exited", map[string]any{"node_id": testWinNodeID, "notice": core.ServiceExitNotice{Hint: core.ExitHintOOM}})})
		wr := sr.ensureAgentBenchWorkspace()
		wr.opened, wr.readErr = &agentTask{id: "rs1", nodeID: testWinNodeID}, &core.ApiError{Code: "remote_rpc_failed"}
		sr.openFeedbackDialogGeneral()
		lp := sr.feedbackDialog.buildPayload()
		sr.selectViewNode(testWinNodeID)
		reg := sr.activeRegistry()
		sr.selected, sr.engine, sr.model, wr.selected, wr.context = "benchmarks", reg.Engines[0].Name, reg.Models[0].Name, true, inferyard.AgentInteractionTier200K
		sr.openFeedbackDialogGeneral()
		wp := sr.feedbackDialog.buildPayload()
		sr.nodes.snapshots[1].Downloads = []core.RemoteDownloadTask{winDL, {TaskID: "rd2", Kind: "engine_update", Title: "vLLM", SourceURL: "https://example.com/vllm", State: "done", StartedAt: "2026-12-19T14:21:00Z", FinishedAt: ptr("2026-12-19T14:22:00Z")}}
		sr.selected, wr.readErr = "settings", nil
		sr.openFeedbackDialogGeneral()
		if lp.ErrorCode != "" || strings.Contains(strings.Join(lp.Diagnostics.RecentEvents, "\n"), "node.job") ||
			wp.Diagnostics.Context["selected_engine_family"] != "llama-cpp" || wp.Diagnostics.Context["agent_block_reason"] == "" || !strings.Contains(strings.Join(wp.Diagnostics.RecentEvents, "\n"), "node.service.exited: oom") ||
			pr.OSPlatform != "linux/amd64" || pr.Diagnostics.CLIVersion != "0.9.1" || !strings.Contains(pr.HardwareLabel, "NVIDIA H100 PCIe") || len(pr.Diagnostics.RecentEvents) != 0 || pr.Diagnostics.Context["page"] != nil || pr.Diagnostics.Context["remote_online"] != false ||
			!toggledOff || pu.OSPlatform != "" || pu.HardwareLabel != "" || pu.Diagnostics.CLIVersion != "" ||
			prd.OSPlatform != "windows/amd64" || prd.ErrorCode != "engine_upgrade_failed" || !strings.Contains(prd.Diagnostics.LogTail, "connection reset") || strings.Contains(prd.Diagnostics.LogTail, "bob") || sr.feedbackDialog.buildPayload().ErrorCode != "" {
			t.Fatalf("remote feedback failed: lp=%+v wp=%+v pr=%+v pu=%+v prd=%+v toggled=%v lastErr=%q", lp.ErrorCode, wp.Diagnostics.Context, pr.OSPlatform, pu.OSPlatform, prd.ErrorCode, toggledOff, sr.feedbackDialog.buildPayload().ErrorCode)
		}
	})
}
