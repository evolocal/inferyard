package community

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"inferyard/internal/analysis"
	"pgregory.net/rapid"
)

func TestPropScanRunJSONLLongLinesAndCorruptFailClosed(t *testing.T) {
	hugePad := bytes.Repeat([]byte("x"), 16*1024*1024+2048)
	medPad := bytes.Repeat([]byte("y"), 96*1024)

	writeRun := func(t *rapid.T, eventsName string, eventsBody []byte) string {
		dir := filepath.Join(os.TempDir(), fmt.Sprintf("iy-prop-jsonl-%d-%s", os.Getpid(), rapid.StringMatching(`[a-z0-9]{8}`).Draw(t, "dirSuffix")))
		if err := os.MkdirAll(filepath.Join(dir, "report"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, eventsName), eventsBody, 0o644); err != nil {
			t.Fatalf("write events: %v", err)
		}
		sum := sha256.Sum256(eventsBody)
		manifest := map[string]any{
			"schema_version": 3,
			"sealed":         true,
			"files": map[string]any{
				eventsName: map[string]any{
					"sha256":  hex.EncodeToString(sum[:]),
					"bytes":   int64(len(eventsBody)),
					"derived": false,
				},
			},
		}
		mRaw, _ := json.Marshal(manifest)
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mRaw, 0o644); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		studio := map[string]any{
			"kind": "studio-report.v1",
			"runs": []any{
				map[string]any{
					"source": map[string]any{"run_id": "run-prop"},
					"model":  "qwen3-8b-q4",
					"facets": map[string]any{"bundle_label": "zh-core · 3.0"},
					"profile": map[string]any{
						"engine":  map[string]any{"family": "llama-cpp", "backend": "metal"},
						"machine": map[string]any{"gpu": "Apple M4 Max", "memory_total_bytes": int64(64) << 30},
					},
					"dashboard": map[string]any{
						"quality":                map[string]any{"numerator": 80, "denominator": 100, "excluded": 0, "complete": true},
						"throughput":             map[string]any{"decode_tokens_per_second": 55.5},
						"sampled_peak_rss_bytes": int64(4) << 30,
					},
				},
			},
		}
		sRaw, _ := json.Marshal(studio)
		if err := os.WriteFile(filepath.Join(dir, "report", "studio.json"), sRaw, 0o644); err != nil {
			t.Fatalf("write studio: %v", err)
		}
		return dir
	}

	rapid.Check(t, func(t *rapid.T) {
		mode := rapid.IntRange(0, 9).Draw(t, "mode")
		switch {
		case mode <= 2:
			corrupt := []byte(rapid.StringMatching(`[A-Za-z0-9_-]{8,64}`).Draw(t, "corrupt"))
			dir := writeRun(t, "events.jsonl.gz", corrupt)
			defer func() { _ = os.RemoveAll(dir) }()
			if _, err := ProjectRunDir(dir, ProjectOptions{}); err == nil {
				t.Fatalf("corrupt events.jsonl.gz succeeded silently")
			}
		case mode == 3:
			scorer := rapid.SampledFrom([]string{"phase2.v1", "phase2.v2", "ext:prop-scorer.v1"}).Draw(t, "hugeScorer")
			var buf bytes.Buffer
			buf.Grow(len(hugePad) + 256)
			buf.WriteString(`{"event_type":"content","data":{"text":"`)
			buf.Write(hugePad)
			buf.WriteString("\"}}\n")
			fmt.Fprintf(&buf, "{\"event_type\":\"score\",\"data\":{\"scorer_version\":%q}}\n", scorer)
			dir := writeRun(t, "events.jsonl", buf.Bytes())
			defer func() { _ = os.RemoveAll(dir) }()
			payload, err := ProjectRunDir(dir, ProjectOptions{})
			if strings.HasPrefix(scorer, "ext:") {
				if err == nil || !strings.Contains(err.Error(), "external_extension_not_submittable") {
					t.Fatalf("huge line bypassed external scorer rejection: err=%v", err)
				}
			} else if err != nil || payload.ScorerVersion != scorer {
				t.Fatalf("huge line ProjectRunDir = (%q, %v), want %q/nil", payload.ScorerVersion, err, scorer)
			}
		default:
			scorer := rapid.SampledFrom([]string{"phase2.v1", "phase2.v2", "phase2.v3"}).Draw(t, "medScorer")
			extra := rapid.IntRange(0, 16384).Draw(t, "extra")
			var buf bytes.Buffer
			buf.Grow(len(medPad) + extra + 256)
			buf.WriteString(`{"event_type":"content","data":{"text":"`)
			buf.Write(medPad)
			buf.Write(bytes.Repeat([]byte("z"), extra))
			buf.WriteString("\"}}\n")
			fmt.Fprintf(&buf, "{\"event_type\":\"score\",\"data\":{\"scorer_version\":%q}}\n", scorer)
			dir := writeRun(t, "events.jsonl", buf.Bytes())
			defer func() { _ = os.RemoveAll(dir) }()
			payload, err := ProjectRunDir(dir, ProjectOptions{})
			if err != nil || payload.ScorerVersion != scorer {
				t.Fatalf("long line ProjectRunDir = (%q, %v), want %q/nil", payload.ScorerVersion, err, scorer)
			}
		}
	})
}

func TestPropPostgRESTPagedArbitraryServerCap(t *testing.T) {
	var (
		mu             sync.Mutex
		totalRows      int
		serverCap      int
		emitExactTotal bool
		faultMode      int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tot, capN, exact, fault := totalRows, serverCap, emitExactTotal, faultMode
		mu.Unlock()

		parts := strings.SplitN(r.Header.Get("Range"), "-", 2)
		from, _ := strconv.Atoi(parts[0])
		to, _ := strconv.Atoi(parts[1])
		w.Header().Set("Content-Type", "application/json")

		if fault == 1 && from > 0 {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `[]`)
			return
		}
		if fault == 2 && from > 0 {
			rows := make([]AggregateEntry, min(capN, tot))
			for i := range rows {
				rows[i] = AggregateEntry{ArtifactID: fmt.Sprintf("art-%04d", i), SampleCount: 1}
			}
			w.Header().Set("Content-Range", fmt.Sprintf("0-%d/%d", len(rows)-1, tot))
			w.WriteHeader(http.StatusPartialContent)
			_ = json.NewEncoder(w).Encode(rows)
			return
		}

		count := min(capN, min(to-from+1, tot-from))
		if count < 0 {
			count = 0
		}
		rows := make([]AggregateEntry, count)
		for i := range rows {
			rows[i] = AggregateEntry{
				ArtifactID:    fmt.Sprintf("art-%04d", from+i),
				HardwareClass: "apple-m4",
				Engine:        "llama-cpp",
				Backend:       "metal",
				Suite:         "zh-core",
				SampleCount:   5,
			}
		}
		if count > 0 {
			if exact && from == 0 {
				w.Header().Set("Content-Range", fmt.Sprintf("%d-%d/%d", from, from+count-1, tot))
			} else {
				w.Header().Set("Content-Range", fmt.Sprintf("%d-%d/*", from, from+count-1))
			}
		}
		if from+count < tot {
			w.WriteHeader(http.StatusPartialContent)
		}
		_ = json.NewEncoder(w).Encode(rows)
	}))
	defer srv.Close()

	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-prop-test")

	rapid.Check(t, func(t *rapid.T) {
		capN := rapid.IntRange(1, 120).Draw(t, "serverCap")
		tot := rapid.IntRange(capN+1, min(capN*6, 450)).Draw(t, "totalRows")
		exact := rapid.Bool().Draw(t, "emitExactTotal")

		mu.Lock()
		totalRows, serverCap, emitExactTotal, faultMode = tot, capN, exact, 0
		mu.Unlock()

		rows, gotTotal, err := fetchPostgRESTPaged[AggregateEntry](context.Background(), srv.Client(), "public_community_aggregates", "", []string{aggBaseCols})
		if err != nil {
			t.Fatalf("fetchPostgRESTPaged(cap=%d, tot=%d, exact=%v) failed: %v", capN, tot, exact, err)
		}
		if len(rows) != tot || gotTotal != tot {
			t.Fatalf("pagination truncated: cap=%d got len=%d total=%d, want %d", capN, len(rows), gotTotal, tot)
		}
		for i, r := range rows {
			want := fmt.Sprintf("art-%04d", i)
			if r.ArtifactID != want {
				t.Fatalf("row[%d].ArtifactID = %q, want %q", i, r.ArtifactID, want)
			}
		}

		fault := rapid.IntRange(1, 2).Draw(t, "fault")
		mu.Lock()
		totalRows, serverCap, emitExactTotal, faultMode = tot, capN, true, fault
		mu.Unlock()
		if _, _, err := fetchPostgRESTPaged[AggregateEntry](context.Background(), srv.Client(), "public_community_aggregates", "", []string{aggBaseCols}); err == nil {
			t.Fatalf("fault=%d succeeded silently instead of failing closed", fault)
		}
	})
}

func TestPropEnsureAndFetchMyProfileErrorsFailClosed(t *testing.T) {
	var (
		mu        sync.Mutex
		rpcStatus int
		rpcBody   string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		st, body := rpcStatus, rpcBody
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/rpc/ensure_my_profile") {
			w.WriteHeader(st)
			_, _ = io.WriteString(w, body)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `[{"id":1,"user_id":"uid-prop","github_login":"alice"}]`)
	}))
	defer srv.Close()

	authPath := filepath.Join(t.TempDir(), "auth.json")
	t.Setenv("INFERYARD_AUTH_PATH", authPath)
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-prop")
	credRaw, _ := json.Marshal(Credentials{
		SchemaVersion: 1,
		SupabaseURL:   srv.URL,
		AccessToken:   "tok-prop",
		RefreshToken:  "ref-prop",
		UserID:        "uid-prop",
		GitHubLogin:   "alice",
	})
	if err := os.WriteFile(authPath, credRaw, 0o600); err != nil {
		t.Fatalf("write creds: %v", err)
	}

	rapid.Check(t, func(t *rapid.T) {
		badKind := rapid.IntRange(0, 1).Draw(t, "badKind")
		mu.Lock()
		if badKind == 0 {
			rpcStatus = rapid.SampledFrom([]int{400, 403, 500, 502, 503}).Draw(t, "errStatus")
			rpcBody = `{"message":"boom"}`
		} else {
			rpcStatus = http.StatusOK
			rpcBody = rapid.SampledFrom([]string{`<html>bad</html>`, `{not-json`, `[{"user_id":123}]`}).Draw(t, "corruptBody")
		}
		mu.Unlock()

		if prof, err := EnsureAndFetchMyProfile(context.Background(), "uid-prop", srv.Client()); err == nil {
			t.Fatalf("EnsureAndFetchMyProfile succeeded silently on badKind=%d: %+v", badKind, prof)
		}
	})
}

func TestPropAggregateEntryRoundedMemoryBytes(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		whole := rapid.Int64Range(0, 1<<50).Draw(t, "whole")
		frac := rapid.IntRange(1, 999).Draw(t, "frac")
		rawNum := fmt.Sprintf("%d.%03d", whole, frac)
		fVal, _ := strconv.ParseFloat(rawNum, 64)
		want := int64(math.Round(fVal))

		payload := fmt.Sprintf(`{"artifact_id":"m1","median_peak_mem_bytes":%s,"median_peak_gpu_mem_bytes":%s}`, rawNum, rawNum)
		var entry AggregateEntry
		if err := json.Unmarshal([]byte(payload), &entry); err != nil {
			t.Fatalf("Unmarshal(%s) failed: %v", payload, err)
		}
		if entry.MedianPeakMemBytes == nil || *entry.MedianPeakMemBytes != want {
			t.Fatalf("MedianPeakMemBytes = %v, want %d (raw %s)", entry.MedianPeakMemBytes, want, rawNum)
		}
		if entry.MedianPeakGPUMemBytes == nil || *entry.MedianPeakGPUMemBytes != want {
			t.Fatalf("MedianPeakGPUMemBytes = %v, want %d (raw %s)", entry.MedianPeakGPUMemBytes, want, rawNum)
		}

		var nullEntry AggregateEntry
		if err := json.Unmarshal([]byte(`{"artifact_id":"m2","median_peak_mem_bytes":null,"median_peak_gpu_mem_bytes":null}`), &nullEntry); err != nil {
			t.Fatalf("null unmarshal failed: %v", err)
		}
		if nullEntry.MedianPeakMemBytes != nil || nullEntry.MedianPeakGPUMemBytes != nil {
			t.Fatalf("null fields did not decode to nil: %+v", nullEntry)
		}

		badVal := rapid.SampledFrom([]string{`"12345"`, `-1`, `-12.5`, `1e30`, `true`}).Draw(t, "badVal")
		var badEntry AggregateEntry
		if err := json.Unmarshal([]byte(`{"artifact_id":"m3","median_peak_mem_bytes":`+badVal+`}`), &badEntry); err == nil {
			t.Fatalf("Unmarshal accepted invalid memory bytes %s: %+v", badVal, badEntry.MedianPeakMemBytes)
		}
	})
}

func TestPropProjectionOrderQueryStripsMissingCols(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		hasAgentInQuery := rapid.Bool().Draw(t, "hasAgentInQuery")
		hasCtxInQuery := rapid.Bool().Draw(t, "hasCtxInQuery")
		hasAgentInCols := rapid.Bool().Draw(t, "hasAgentInCols")
		hasCtxInCols := rapid.Bool().Draw(t, "hasCtxInCols")

		query := "suite=neq.zh-svg-pelican&order=sample_count.desc,artifact_id.asc"
		if hasAgentInQuery {
			query += ",agent_id.asc"
		}
		if hasCtxInQuery {
			query += ",context_tier.asc"
		}
		cols := "artifact_id,sample_count"
		if hasAgentInCols {
			cols += ",agent_id"
		}
		if hasCtxInCols {
			cols += ",context_tier"
		}

		got := projectionOrderQuery(query, cols)
		if !strings.HasPrefix(got, "suite=neq.zh-svg-pelican&order=sample_count.desc,artifact_id.asc") {
			t.Fatalf("base order query corrupted: %q", got)
		}
		wantCtx := hasCtxInQuery && hasCtxInCols
		if strings.Contains(got, ",context_tier.asc") != wantCtx {
			t.Fatalf("projectionOrderQuery(%q, %q) = %q, want context_tier=%v", query, cols, got, wantCtx)
		}
		wantAgent := hasAgentInQuery && hasAgentInCols
		if strings.Contains(got, ",agent_id.asc") != wantAgent {
			t.Fatalf("projectionOrderQuery(%q, %q) = %q, want agent_id=%v", query, cols, got, wantAgent)
		}
	})
}

func TestPropSubmissionSVGValidatorRejectsXSSVectors(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kind := rapid.IntRange(0, 7).Draw(t, "attackKind")
		var bad string
		switch kind {
		case 0:
			tag := rapid.SampledFrom([]string{"script", "SCRIPT", "foreignObject", "iframe", "object", "embed", "set", "handler", "portal"}).Draw(t, "badTag")
			bad = fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg"><%s>alert(1)</%s></svg>`, tag, tag)
		case 1:
			ev := rapid.SampledFrom([]string{"onload", "onclick", "OnError", "onmouseover", "x:onload"}).Draw(t, "evAttr")
			bad = fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg"><rect %s="alert(1)" width="10" height="10"/></svg>`, ev)
		case 2:
			scheme := rapid.SampledFrom([]string{
				"javascript:alert(1)",
				"&#106;avascript:alert(1)",
				"&#x6a;avascript&colon;alert(1)",
				"java\tscript:alert(1)",
				"vbscript:msgbox(1)",
				"data:text/html,<script>alert(1)</script>",
			}).Draw(t, "scheme")
			bad = fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg"><a href="%s"><rect width="10" height="10"/></a></svg>`, scheme)
		case 3:
			css := rapid.SampledFrom([]string{
				`body{background:\75 rl(javascript:alert(1))}`,
				`rect{fill:url(\64 ata:text/html,x)}`,
				`rect{width:ex/*c*/pression(alert(1))}`,
				`@im\70 ort url(https://evil.invalid/a.css);`,
				`<![CDATA[rect{background:url(javascript:alert(1))}]]>`,
			}).Draw(t, "css")
			bad = fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg"><style>%s</style><rect width="10" height="10"/></svg>`, css)
		case 4:
			bad = `<svg xmlns="http://www.w3.org/2000/svg"><rect style="background:\75 rl(javascript:alert(1))" width="10" height="10"/></svg>`
		case 5:
			bad = `<!DOCTYPE svg [<!ENTITY x "y">]><svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10"/></svg>`
		case 6:
			bad = `<svg xmlns="http://www.w3.org/2000/svg"><animate attributeName="href" to="https://evil.invalid"/></svg>`
		case 7:
			bad = `<svg xmlns="http://www.w3.org/2000/svg" xmlns:h="http://www.w3.org/1999/xhtml"><rect width="10" height="10"/></svg>`
		}

		res := selectSubmissionSVGs([]analysis.SVGRequestOutput{{
			CaseID: "case_01",
			Status: "ok",
			SVG:    &bad,
		}})
		if len(res) != 0 {
			t.Fatalf("selectSubmissionSVGs accepted malicious SVG (kind=%d): %s", kind, bad)
		}

		w := rapid.IntRange(10, 400).Draw(t, "w")
		h := rapid.IntRange(10, 400).Draw(t, "h")
		fill := rapid.SampledFrom([]string{"#112233", "#ff9900", "steelblue", "none"}).Draw(t, "fill")
		withDecl := rapid.Bool().Draw(t, "withDecl")
		good := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d"><style>.c{fill:%s;}</style><g><rect class="c" width="%d" height="%d"/></g></svg>`, w, h, fill, w/2, h/2)
		if withDecl {
			good = `<?xml version="1.0" encoding="UTF-8"?>` + good
		}
		goodRes := selectSubmissionSVGs([]analysis.SVGRequestOutput{{
			CaseID: "case_02",
			Status: "ok",
			SVG:    &good,
		}})
		if len(goodRes) != 1 || goodRes[0].SVG != good {
			t.Fatalf("selectSubmissionSVGs rejected clean SVG: %s", good)
		}
	})
}
