package clientconnect

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/toml"
	"pgregory.net/rapid"
)

func drawTOMLIdent(t *rapid.T, label string) string {
	return rapid.StringMatching(`[a-z][a-z0-9_]{1,7}`).Draw(t, label)
}

func drawTOMLSafeText(t *rapid.T, label string) string {
	return rapid.StringMatching(`[a-zA-Z0-9 _.:/=-]{1,18}`).Draw(t, label)
}

func TestPropB84517TOMLMultilineStringsProtectHeaders(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p0, p1 := drawTOMLIdent(t, "p0"), drawTOMLIdent(t, "p1")
		sec, siblingSub := p0+"."+p1, p1+"_extra"
		mlKey, rootKey := "notes_"+drawTOMLIdent(t, "ml_key"), "model_"+drawTOMLIdent(t, "root_key")
		rootVal, sibVal := drawTOMLSafeText(t, "root_val"), drawTOMLSafeText(t, "sib_val")
		fakeOther := "fake_" + drawTOMLIdent(t, "fake_other")
		useLiteral := rapid.Bool().Draw(t, "use_literal")
		fakeHdr := fmt.Sprintf("[%s.%s]", p0, p1)
		if rapid.Bool().Draw(t, "use_quoted_fake") {
			fakeHdr = fmt.Sprintf("[%s.%q]", p0, p1)
		}

		quoteDelim, sampleLine, commentLine := `"""`, `Escaped \"\"\" and \" quotes:`, `# """ fake comment`
		if useLiteral {
			quoteDelim, sampleLine, commentLine = "'''", `C:\Users\dev\path\`, "# ''' fake comment"
		}
		mlBody := []string{
			sampleLine,
			fakeHdr,
			fmt.Sprintf(`base_url = "http://fake.local/%s"`, drawTOMLIdent(t, "fake_u")),
			fmt.Sprintf("[%s]", fakeOther),
			"keep = true",
		}
		docLines := []string{fmt.Sprintf("%s = %q", rootKey, rootVal)}
		if rapid.Bool().Draw(t, "add_comment_triple") {
			docLines = append(docLines, commentLine)
		}
		docLines = append(docLines, mlKey+" = "+quoteDelim)
		docLines = append(docLines, mlBody...)
		docLines = append(docLines, quoteDelim, "", fmt.Sprintf("[%s.%s]", p0, siblingSub), fmt.Sprintf("label = %q", sibVal), "")
		existing := strings.Join(docLines, "\n")

		var origDoc map[string]any
		if _, err := toml.Decode(existing, &origDoc); err != nil {
			t.Fatalf("generated existing TOML invalid: %v\n%s", err, existing)
		}
		wantML, _ := origDoc[mlKey].(string)

		if out, removed, delFile, err := restoreTOMLSection([]byte(existing), sec); err != nil || removed || delFile || out != nil {
			t.Fatalf("restoreTOMLSection touched header inside multiline string: removed=%v delFile=%v err=%v out=%q", removed, delFile, err, out)
		}

		url1 := fmt.Sprintf("http://127.0.0.1:%d/v1", rapid.IntRange(10000, 19999).Draw(t, "port1"))
		applied1, err := applyTOMLSection([]byte(existing), sec, fmt.Sprintf("name = \"InferYard\"\nbase_url = %q", url1))
		if err != nil {
			t.Fatalf("applyTOMLSection(1): %v\nexisting:\n%s", err, existing)
		}
		var doc1 map[string]any
		if _, err := toml.Decode(string(applied1), &doc1); err != nil {
			t.Fatalf("applied1 TOML invalid: %v\n%s", err, applied1)
		}
		if gotML, _ := doc1[mlKey].(string); gotML != wantML {
			t.Fatalf("apply1 corrupted multiline value: got %q want %q", gotML, wantML)
		}
		if tbl1, ok := lookupTOMLTable(doc1, []string{p0, p1}); !ok || tbl1["base_url"] != url1 {
			t.Fatalf("apply1 missing target section [%s]: %#v", sec, tbl1)
		}
		if sib1, ok := lookupTOMLTable(doc1, []string{p0, siblingSub}); !ok || sib1["label"] != sibVal {
			t.Fatalf("apply1 corrupted sibling [%s.%s]: %#v", p0, siblingSub, sib1)
		}

		url2 := fmt.Sprintf("http://127.0.0.1:%d/v1", rapid.IntRange(20000, 29999).Draw(t, "port2"))
		applied2, err := applyTOMLSection(applied1, sec, fmt.Sprintf("name = \"InferYard\"\nbase_url = %q", url2))
		if err != nil {
			t.Fatalf("applyTOMLSection(2): %v", err)
		}
		var doc2 map[string]any
		if _, err := toml.Decode(string(applied2), &doc2); err != nil {
			t.Fatalf("applied2 TOML invalid: %v\n%s", err, applied2)
		}
		if gotML, _ := doc2[mlKey].(string); gotML != wantML {
			t.Fatalf("apply2 corrupted multiline value: got %q want %q", gotML, wantML)
		}
		if tbl2, ok := lookupTOMLTable(doc2, []string{p0, p1}); !ok || tbl2["base_url"] != url2 {
			t.Fatalf("apply2 did not update target section: %#v", tbl2)
		}

		restored, removed, delFile, err := restoreTOMLSection(applied2, sec)
		if err != nil || !removed || delFile {
			t.Fatalf("round-trip restore failed: removed=%v delFile=%v err=%v", removed, delFile, err)
		}
		var docR map[string]any
		if _, err := toml.Decode(string(restored), &docR); err != nil {
			t.Fatalf("restored TOML invalid: %v\n%s", err, restored)
		}
		if _, exists := lookupTOMLTable(docR, []string{p0, p1}); exists {
			t.Fatalf("target section [%s] survived restore:\n%s", sec, restored)
		}
		if gotML, _ := docR[mlKey].(string); gotML != wantML {
			t.Fatalf("restore corrupted multiline string: got %q want %q", gotML, wantML)
		}
		if sibR, ok := lookupTOMLTable(docR, []string{p0, siblingSub}); !ok || sibR["label"] != sibVal || docR[rootKey] != rootVal {
			t.Fatalf("restore corrupted unrelated entries: %#v", docR)
		}
	})
}

func TestPropB84517TOMLSubtableHierarchyRestore(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p0, p1 := drawTOMLIdent(t, "p0"), drawTOMLIdent(t, "p1")
		sec, sibName := p0+"."+p1, p1+"_extra"
		sub1, sub2 := "hdr_"+drawTOMLIdent(t, "sub1"), "deep_"+drawTOMLIdent(t, "sub2")
		arrName := "items_" + drawTOMLIdent(t, "arr")
		featName := "feat_" + drawTOMLIdent(t, "feat")
		if featName == p0 {
			featName = "other_" + featName
		}
		withSiblings := rapid.Bool().Draw(t, "with_siblings")
		quoteOwned := rapid.Bool().Draw(t, "quote_owned")

		ownedHdr := func(extra string) string {
			base := p0 + "." + p1
			if quoteOwned {
				base = fmt.Sprintf("%s.%q", p0, p1)
			}
			if extra == "" {
				return "[" + base + "]"
			}
			return "[" + base + "." + extra + "]"
		}

		blocks := []string{
			fmt.Sprintf("%s\nname = \"InferYard\"\nbase_url = \"http://127.0.0.1:11435/v1\"", ownedHdr("")),
			fmt.Sprintf("%s\nX-Header = \"1\"", ownedHdr(sub1)),
			fmt.Sprintf("%s\nnested = true", ownedHdr(sub2+".leaf")),
			fmt.Sprintf("[[%s.%s.%s]]\nk = \"v\"", p0, p1, arrName),
		}
		sibVal := drawTOMLSafeText(t, "sib_val")
		featVal := rapid.IntRange(1, 999).Draw(t, "feat_val")
		if withSiblings {
			blocks = append(blocks,
				fmt.Sprintf("[%s.%s]\nname = %q", p0, sibName, sibVal),
				fmt.Sprintf("[%s]\ncount = %d", featName, featVal),
			)
		}

		perm := rapid.Permutation(blocks).Draw(t, "perm")
		var parts []string
		if withSiblings {
			parts = append(parts, "root_flag = true")
		}
		existing := strings.Join(append(parts, perm...), "\n\n") + "\n"

		var pre map[string]any
		if _, err := toml.Decode(existing, &pre); err != nil {
			t.Fatalf("generated TOML invalid: %v\n%s", err, existing)
		}

		out, removed, delFile, err := restoreTOMLSection([]byte(existing), sec)
		if err != nil || !removed {
			t.Fatalf("restoreTOMLSection failed: removed=%v delFile=%v err=%v", removed, delFile, err)
		}
		if !withSiblings {
			if !delFile || out != nil {
				t.Fatalf("owned-only restore expected delFile=true out=nil, got delFile=%v out=%q", delFile, out)
			}
			return
		}
		if delFile {
			t.Fatalf("restore with siblings unexpectedly requested delFile=true")
		}
		var post map[string]any
		if _, err := toml.Decode(string(out), &post); err != nil {
			t.Fatalf("restored TOML invalid: %v\n%s", err, out)
		}
		if _, exists := lookupTOMLTable(post, []string{p0, p1}); exists {
			t.Fatalf("owned section or subtable [%s] survived restore:\n%s", sec, out)
		}
		if sib, ok := lookupTOMLTable(post, []string{p0, sibName}); !ok || sib["name"] != sibVal {
			t.Fatalf("sibling [%s.%s] lost or mutated: %#v", p0, sibName, sib)
		}
		if feat, ok := lookupTOMLTable(post, []string{featName}); !ok || feat["count"] != int64(featVal) || post["root_flag"] != true {
			t.Fatalf("sibling [%s] or root_flag lost: %#v", featName, post)
		}
		if _, removed2, _, err := restoreTOMLSection(out, sec); err != nil || removed2 {
			t.Fatalf("second restore not idempotent: removed=%v err=%v", removed2, err)
		}
	})
}

func TestPropB84518YAMLProviderBlockNullAndIncompatibleInputs(t *testing.T) {
	keyGen := rapid.StringMatching(`[a-z][a-z0-9-]{1,7}`).Filter(func(s string) bool {
		return s != "other" && s != "default-model"
	})
	nullishGen := rapid.SampledFrom([]string{"null", "NULL", "Null", "~", "{}"})

	rapid.Check(t, func(t *rapid.T) {
		p0, p1 := keyGen.Draw(t, "p0"), keyGen.Draw(t, "p1")
		pid := rapid.SampledFrom([]string{"inferyard", "iy-" + drawTOMLIdent(t, "pid")}).Draw(t, "pid")
		sec := []string{p0, p1}
		block := fmt.Sprintf("%s:\n  baseURL: \"http://127.0.0.1:11435/v1\"", pid)
		beginMarker, endMarker := yamlBlockMarkers(pid)

		nullVal := nullishGen.Draw(t, "null_val")
		inlineComment := ""
		if rapid.Bool().Draw(t, "with_comment") {
			inlineComment = " # inline note"
		}
		sibVal := drawTOMLIdent(t, "sib_val")

		placement := rapid.IntRange(0, 4).Draw(t, "placement")
		var existing, wantKeep string
		expectDeleteOnRestore := false
		switch placement {
		case 0:
			existing = nullVal + inlineComment + "\n"
			expectDeleteOnRestore = true
		case 1:
			existing = "---\n" + nullVal + inlineComment + "\n"
		case 2:
			existing = fmt.Sprintf("%s: %s%s\nother: %s\n", p0, nullVal, inlineComment, sibVal)
			wantKeep = "other: " + sibVal
		case 3:
			existing = fmt.Sprintf("%s:\n  %s: %s%s\n  default-model: %s\n", p0, p1, nullVal, inlineComment, sibVal)
			wantKeep = "default-model: " + sibVal
		default:
			existing = fmt.Sprintf("%s:\n    %s: %s%s\n    default-model: %s\n", p0, p1, nullVal, inlineComment, sibVal)
			wantKeep = "default-model: " + sibVal
		}

		out, err := applyYAMLProviderBlock([]byte(existing), sec, pid, block)
		if err != nil {
			t.Fatalf("applyYAMLProviderBlock(placement=%d) failed: %v\nexisting:\n%s", placement, err, existing)
		}
		s := string(out)
		lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
		p0Idx := findYAMLKeyLine(lines, 0, len(lines), 0, p0)
		if p0Idx < 0 || strings.TrimSpace(lines[p0Idx]) != p0+":" {
			t.Fatalf("expected clean parent key %q: in output:\n%s", p0, s)
		}
		if beginIdx, endIdx := findYAMLDelimitedRange(lines, beginMarker, endMarker); beginIdx <= p0Idx || endIdx < beginIdx {
			t.Fatalf("managed block markers missing or misordered in output:\n%s", s)
		}
		if wantKeep != "" && !strings.Contains(s, wantKeep) {
			t.Fatalf("sibling %q lost in output:\n%s", wantKeep, s)
		}
		if out2, err := applyYAMLProviderBlock(out, sec, pid, block); err != nil || string(out2) != s {
			t.Fatalf("re-apply not idempotent: err=%v\n---1---\n%s\n---2---\n%s", err, s, out2)
		}
		restored, removed, delFile, err := restoreYAMLProviderBlock(out, sec, pid)
		if err != nil || !removed {
			t.Fatalf("restoreYAMLProviderBlock failed: removed=%v delFile=%v err=%v", removed, delFile, err)
		}
		if expectDeleteOnRestore {
			if !delFile || restored != nil {
				t.Fatalf("expected root-null restore to delete file, got delFile=%v out=%q", delFile, restored)
			}
		} else if wantKeep != "" && !strings.Contains(string(restored), wantKeep) {
			t.Fatalf("restore lost sibling %q:\n%s", wantKeep, restored)
		}

		badCases := []string{
			"- item1\n- item2\n",
			"[]\n",
			"[a, b]\n",
			"plain-scalar\n",
			"{other: 1}\n",
			fmt.Sprintf("%s: []\n", p0),
			fmt.Sprintf("%s: \"disabled\"\n", p0),
			fmt.Sprintf("%s:\n  %s: []\n", p0, p1),
			fmt.Sprintf("%s:\n  %s: true\n", p0, p1),
			fmt.Sprintf("%s:\n  - name: seq\n", p0),
			fmt.Sprintf("%s:\n  %s:\n    - name: seq\n", p0, p1),
			fmt.Sprintf("%s:\n  %s:\n  - name: flush_seq\n", p0, p1),
			fmt.Sprintf("%s\n%s\n%s\n", beginMarker, block, endMarker),
		}
		badIdx := rapid.IntRange(0, len(badCases)-1).Draw(t, "bad_case")
		if badOut, err := applyYAMLProviderBlock([]byte(badCases[badIdx]), sec, pid, block); err == nil {
			t.Fatalf("applyYAMLProviderBlock accepted incompatible YAML (case=%d):\ninput:\n%s\noutput:\n%s", badIdx, badCases[badIdx], badOut)
		}
	})
}

func TestPropG49FileTemplateOwnershipRestoreGuard(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		clientID := "cli-" + drawTOMLIdent(t, "cid")
		sentinelKey := "marker_" + drawTOMLIdent(t, "skey")
		sentinelVal := "val_" + drawTOMLIdent(t, "sval")
		modelID := "model-" + drawTOMLIdent(t, "model")
		port := rapid.IntRange(11435, 19999).Draw(t, "port")
		cfgPath := filepath.Clean(fmt.Sprintf("/tmp/iy-g49/%s/config.json", clientID))

		spec := ClientSpec{
			SchemaVersion: ClientSpecSchemaVersion,
			ID:            clientID,
			DisplayName:   "TestCLI",
			Kind:          ClientKindCLI,
			WireAPI:       WireAPIChatCompletions,
			Detect:        ClientDetectSpec{Binary: clientID, ConfigPath: cfgPath},
			ConfigWrite: ClientWriteSpec{
				Mode:       "file_template",
				Path:       cfgPath,
				ProviderID: "inferyard",
				Template: fmt.Sprintf(
					"{\n  %q: %q,\n  \"baseUrl\": \"{{gateway_base_url}}\",\n  \"model\": \"{{current_model}}\",\n  \"apiKey\": \"{{api_key}}\",\n  \"path\": \"{{config_path}}\"\n}",
					sentinelKey, sentinelVal,
				),
			},
		}

		files := map[string][]byte{}
		writeCount, removeCount := 0, 0
		deps := declarativeDeps{
			lookPath:    func(string) (string, error) { return "/usr/local/bin/" + clientID, nil },
			userHomeDir: func() (string, error) { return "/tmp/iy-g49", nil },
			getenv:      func(string) string { return "" },
			readFile: func(p string) ([]byte, error) {
				b, ok := files[p]
				if !ok {
					return nil, os.ErrNotExist
				}
				return slices.Clone(b), nil
			},
			writeFile: func(p string, data []byte, _ os.FileMode) error {
				writeCount++
				files[p] = slices.Clone(data)
				return nil
			},
			removeFile: func(p string) error {
				removeCount++
				if _, ok := files[p]; !ok {
					return os.ErrNotExist
				}
				delete(files, p)
				return nil
			},
		}

		conn, err := newDeclarativeConnectorWithDeps(&spec, false, deps)
		if err != nil {
			t.Fatalf("newDeclarativeConnectorWithDeps: %v", err)
		}
		gw := GatewayInfo{
			BaseURL:      fmt.Sprintf("http://127.0.0.1:%d/v1", port),
			Running:      true,
			CurrentModel: modelID,
			Routes:       []GatewayRoute{{ModelID: modelID, UpstreamModel: modelID, IsCurrent: true}},
		}

		if _, err := conn.Apply(context.Background(), gw); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		owned := slices.Clone(files[cfgPath])
		if rapid.Bool().Draw(t, "crlf_owned") {
			files[cfgPath] = []byte("\r\n" + strings.ReplaceAll(string(owned), "\n", "\r\n") + "\r\n")
		}
		if res, err := conn.Restore(context.Background(), gw); err != nil || !res.Removed || removeCount != 1 {
			t.Fatalf("Restore(owned) = (%+v, %v) removeCount=%d", res, err, removeCount)
		}
		if _, exists := files[cfgPath]; exists {
			t.Fatalf("owned file still exists after Restore")
		}

		unmanagedCandidates := [][]byte{
			[]byte(fmt.Sprintf(`{"userOwned": true, "secret": %q}`+"\n", drawTOMLSafeText(t, "u0"))),
			[]byte(fmt.Sprintf("custom_key: %s\n", drawTOMLIdent(t, "u1"))),
			append(slices.Clone(owned), []byte("\n# user-tail\n")...),
			[]byte(strings.Replace(string(owned), sentinelVal, "user_"+sentinelVal, 1)),
			slices.Clone(owned[:len(owned)/2]),
			[]byte("   \n\t\n"),
		}
		uKind := rapid.IntRange(0, len(unmanagedCandidates)-1).Draw(t, "unmanaged_kind")
		unmanaged := unmanagedCandidates[uKind]
		files[cfgPath] = slices.Clone(unmanaged)
		writeCount, removeCount = 0, 0

		res2, err := conn.Restore(context.Background(), gw)
		if err != nil || res2.Removed || removeCount != 0 || writeCount != 0 || !bytes.Equal(files[cfgPath], unmanaged) {
			t.Fatalf("Restore(unmanaged kind=%d) violated guard: res=%+v err=%v remove=%d write=%d", uKind, res2, err, removeCount, writeCount)
		}
	})
}
