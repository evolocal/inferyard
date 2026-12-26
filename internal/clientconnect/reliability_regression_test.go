package clientconnect

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/toml"
)

func TestProbeLocalGatewayRejectsInvalidModelsAndSurfacesScanErrors(t *testing.T) {
	ctx := context.Background()

	for _, body := range []string{"null", "{}", `{"data":null}`, `{"data":"oops"}`, "[]"} {
		t.Run("explicit_rejects_"+body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/health") {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()

			if info, err := ProbeLocalGateway(ctx, srv.URL); err == nil {
				t.Fatalf("ProbeLocalGateway accepted invalid /v1/models %s as %+v", body, info)
			}
		})
	}

	t.Run("explicit_accepts_empty_models_array", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/health") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","data":[]}`)
		}))
		defer srv.Close()

		info, err := ProbeLocalGateway(ctx, srv.URL)
		if err != nil || !info.Running || len(info.Routes) != 0 {
			t.Fatalf("ProbeLocalGateway(empty data array) = (%+v, %v)", info, err)
		}
	})

	t.Run("explicit_surfaces_models_500_even_when_health_ok", func(t *testing.T) {
		var srvURL string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"status":"ok","running":true,"base_url":"%s/v1"}`, srvURL)
				return
			}
			http.Error(w, "internal error", http.StatusInternalServerError)
		}))
		defer srv.Close()
		srvURL = srv.URL

		if info, err := ProbeLocalGateway(ctx, srv.URL); err == nil {
			t.Fatalf("expected explicit probe error when /v1/models returns 500, got %+v", info)
		}
	})

	t.Run("port_scan_surfaces_models_500_error", func(t *testing.T) {
		var srvURL string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"status":"ok","running":true,"base_url":"%s/v1"}`, srvURL)
				return
			}
			http.Error(w, "internal error", http.StatusInternalServerError)
		}))
		defer srv.Close()
		srvURL = srv.URL

		u, _ := url.Parse(srv.URL)
		port, _ := strconv.Atoi(u.Port())
		info, err := probeLocalGatewayWithOptions(ctx, "", gatewayProbeOptions{
			client:    srv.Client(),
			host:      "127.0.0.1",
			startPort: port,
			endPort:   port,
		})
		if err == nil {
			t.Fatalf("expected port-scan error when /v1/models returns 500, got %+v", info)
		}
	})

	t.Run("port_scan_skips_broken_models_port_and_finds_healthy_port", func(t *testing.T) {
		// Find two adjacent ephemeral ports to verify scan continues past broken port.
		var ln1, ln2 net.Listener
		var port1 int
		for range 50 {
			l1, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			p1 := l1.Addr().(*net.TCPAddr).Port
			l2, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p1+1))
			if err == nil {
				ln1, ln2, port1 = l1, l2, p1
				break
			}
			_ = l1.Close()
		}
		if ln1 == nil || ln2 == nil {
			t.Skip("could not allocate two adjacent loopback ports")
		}

		broken := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"status":"ok","running":true,"base_url":"http://127.0.0.1:%d/v1"}`, port1)
				return
			}
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		broken.Listener = ln1
		broken.Start()
		defer broken.Close()

		healthy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/health" {
				_, _ = fmt.Fprintf(w, `{"status":"ok","running":true,"base_url":"http://127.0.0.1:%d/v1"}`, port1+1)
				return
			}
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"qwen3-8b"}]}`)
		}))
		healthy.Listener = ln2
		healthy.Start()
		defer healthy.Close()

		info, err := probeLocalGatewayWithOptions(ctx, "", gatewayProbeOptions{
			client:    healthy.Client(),
			host:      "127.0.0.1",
			startPort: port1,
			endPort:   port1 + 1,
		})
		wantURL := fmt.Sprintf("http://127.0.0.1:%d/v1", port1+1)
		if err != nil || !info.Running || info.BaseURL != wantURL || len(info.Routes) != 1 || info.Routes[0].ModelID != "qwen3-8b" {
			t.Fatalf("port-scan fallback = (%+v, %v), want %s with qwen3-8b", info, err, wantURL)
		}
	})
}

func TestApplyYAMLProviderBlockNullAndSequenceHandling(t *testing.T) {
	block := "inferyard:\n  baseURL: \"http://127.0.0.1:11435/v1\""
	sec := []string{"llm-pi-ai", "providers"}

	t.Run("replaces_null_and_tilde_parent_keys", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			existing string
			wantKeep string
		}{
			{"null_parent", "llm-pi-ai: null\nother: true\n", "other: true"},
			{"tilde_parent", "llm-pi-ai: ~ # comment\nother: true\n", "other: true"},
			{"null_child_providers", "llm-pi-ai:\n  providers: null\n  defaultModel: foo\n", "defaultModel: foo"},
			{"tilde_child_providers", "llm-pi-ai:\n  providers: ~\n  defaultModel: foo\n", "defaultModel: foo"},
			{"null_root_doc", "null\n", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out, err := applyYAMLProviderBlock([]byte(tc.existing), sec, "inferyard", block)
				if err != nil {
					t.Fatalf("applyYAMLProviderBlock(%s): %v", tc.name, err)
				}
				s := string(out)
				if strings.Contains(s, "llm-pi-ai: null") || strings.Contains(s, "llm-pi-ai: ~") || strings.Contains(s, "providers: null") || strings.Contains(s, "providers: ~") {
					t.Fatalf("null scalar left in output:\n%s", s)
				}
				if !strings.Contains(s, "llm-pi-ai:\n  providers:\n    # inferyard:begin\n") {
					t.Fatalf("expected nested block mapping:\n%s", s)
				}
				if tc.wantKeep != "" && !strings.Contains(s, tc.wantKeep) {
					t.Fatalf("lost sibling %q:\n%s", tc.wantKeep, s)
				}
				// Idempotent re-apply.
				out2, err := applyYAMLProviderBlock(out, sec, "inferyard", block)
				if err != nil || string(out2) != s {
					t.Fatalf("re-apply not idempotent: err=%v\n---1---\n%s\n---2---\n%s", err, s, out2)
				}
			})
		}
	})

	t.Run("rejects_incompatible_sequences_and_scalars", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			existing string
		}{
			{"empty_flow_seq_providers", "llm-pi-ai:\n  providers: []\n"},
			{"flow_seq_parent", "llm-pi-ai: [a, b]\n"},
			{"scalar_parent", "llm-pi-ai: \"disabled\"\n"},
			{"scalar_providers", "llm-pi-ai:\n  providers: true\n"},
			{"indented_block_seq_providers", "llm-pi-ai:\n  providers:\n    - name: openai\n"},
			{"flush_block_seq_providers", "llm-pi-ai:\n  providers:\n  - name: openai\n"},
			{"root_sequence", "- item1\n- item2\n"},
			{"root_empty_sequence", "[]\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out, err := applyYAMLProviderBlock([]byte(tc.existing), sec, "inferyard", block)
				if err == nil {
					t.Fatalf("expected error for %s, got output:\n%s", tc.name, out)
				}
			})
		}
	})
}

func TestTOMLMultilineStringsAndSubtableRestore(t *testing.T) {
	t.Run("preserves_section_like_text_in_multiline_basic_and_literal_strings", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			existing string
		}{
			{
				name: "basic_triple_quotes",
				existing: strings.Join([]string{
					`model = "gpt-4"`,
					`notes = """`,
					`Example with escaped \"\"\" quotes:`,
					`[model_providers.inferyard]`,
					`base_url = "http://example"`,
					`[other_example]`,
					`keep_me = true`,
					`"""`,
					"",
				}, "\n"),
			},
			{
				name: "literal_triple_quotes_with_backslash",
				existing: strings.Join([]string{
					`model = "gpt-4"`,
					`raw = '''`,
					`C:\path\`,
					`[model_providers.inferyard]`,
					`base_url = "http://example"`,
					`'''`,
					"",
				}, "\n"),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out, removed, delFile, err := restoreTOMLSection([]byte(tc.existing), "model_providers.inferyard")
				if err != nil || removed || delFile || out != nil {
					t.Fatalf("restoreTOMLSection touched multiline string: removed=%v delFile=%v err=%v out=%q", removed, delFile, err, out)
				}

				// Apply must append a real section rather than splicing inside the string literal.
				applied, err := applyTOMLSection([]byte(tc.existing), "model_providers.inferyard", "name = \"InferYard\"\nbase_url = \"http://127.0.0.1:11435/v1\"")
				if err != nil {
					t.Fatalf("applyTOMLSection: %v", err)
				}
				var doc map[string]any
				if _, err := toml.Decode(string(applied), &doc); err != nil {
					t.Fatalf("applied TOML invalid: %v\n%s", err, applied)
				}
				if _, ok := lookupTOMLTable(doc, []string{"model_providers", "inferyard"}); !ok {
					t.Fatalf("applied TOML missing real [model_providers.inferyard]:\n%s", applied)
				}

				// Restore removes only the real section and preserves the multiline string verbatim.
				restored, removed, delFile, err := restoreTOMLSection(applied, "model_providers.inferyard")
				if err != nil || !removed || delFile || string(restored) != tc.existing {
					t.Fatalf("round-trip restore mismatch: removed=%v delFile=%v err=%v\ngot:\n%s\nwant:\n%s", removed, delFile, err, restored, tc.existing)
				}
			})
		}
	})

	t.Run("removes_owned_subtables_and_detect_reports_unconfigured", func(t *testing.T) {
		existing := strings.Join([]string{
			`model = "o3"`,
			"",
			`[model_providers.inferyard]`,
			`name = "InferYard"`,
			`base_url = "http://127.0.0.1:11435/v1"`,
			"",
			`[model_providers.inferyard.http_headers]`,
			`X-Custom = "1"`,
			"",
			`[features]`,
			`shell_tool = true`,
			"",
			`[[model_providers.inferyard.items]]`,
			`k = "v"`,
			"",
			`[model_providers.inferyard_extra]`,
			`name = "Sibling"`,
			"",
		}, "\n")

		out, removed, delFile, err := restoreTOMLSection([]byte(existing), "model_providers.inferyard")
		if err != nil || !removed || delFile {
			t.Fatalf("restoreTOMLSection: removed=%v delFile=%v err=%v", removed, delFile, err)
		}
		var parsed map[string]any
		if _, err := toml.Decode(string(out), &parsed); err != nil {
			t.Fatalf("restored TOML invalid: %v\n%s", err, out)
		}
		if _, exists := lookupTOMLTable(parsed, []string{"model_providers", "inferyard"}); exists {
			t.Fatalf("owned subtable survived restore:\n%s", out)
		}
		if _, exists := lookupTOMLTable(parsed, []string{"model_providers", "inferyard_extra"}); !exists {
			t.Fatalf("sibling [model_providers.inferyard_extra] was wrongly removed:\n%s", out)
		}
		if _, exists := lookupTOMLTable(parsed, []string{"features"}); !exists {
			t.Fatalf("sibling [features] was wrongly removed:\n%s", out)
		}

		// Verify codex Detect reports Configured=false after restore.
		codexRaw, ok := Lookup("codex")
		if !ok {
			t.Fatal("codex builtin missing")
		}
		orig := codexRaw.(*DeclarativeConnector)
		tmpCfg := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(tmpCfg, out, 0o600); err != nil {
			t.Fatal(err)
		}
		deps := orig.deps
		deps.lookPath = func(string) (string, error) { return "/usr/local/bin/codex", nil }
		deps.probeVersion = func(context.Context, string, []string) string { return "1.0.0" }
		spec := cloneClientSpec(orig.spec)
		spec.ConfigWrite.Path = tmpCfg
		spec.Detect.ConfigPath = tmpCfg
		conn, err := newDeclarativeConnectorWithDeps(&spec, false, deps)
		if err != nil {
			t.Fatal(err)
		}
		st := conn.Detect(context.Background(), GatewayInfo{
			BaseURL:      "http://127.0.0.1:11435/v1",
			Running:      true,
			CurrentModel: "current",
			Routes:       []GatewayRoute{{ModelID: "m1"}},
		})
		if st.Configured {
			t.Fatalf("post-restore codex Detect still reported Configured=true: %+v", st)
		}

		// Idempotent second restore reports removed=false.
		if _, removed2, _, err := restoreTOMLSection(out, "model_providers.inferyard"); err != nil || removed2 {
			t.Fatalf("second restore = (removed=%v, err=%v), want false/nil", removed2, err)
		}
	})
}
