package toml

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func drawDistinctCaseFoldedKeys(t *rapid.T, base string, count int) []string {
	seen := map[string]bool{base: true}
	out := make([]string, 0, count)
	for len(out) < count {
		var b strings.Builder
		for i := 0; i < len(base); i++ {
			ch := base[i]
			if ch >= 'a' && ch <= 'z' && rapid.Bool().Draw(t, fmt.Sprintf("up_%d_%d", len(out), i)) {
				ch = ch - 'a' + 'A'
			}
			b.WriteByte(ch)
		}
		cand := b.String()
		if !seen[cand] {
			seen[cand] = true
			out = append(out, cand)
		}
	}
	return out
}

func TestPropB84547CaseFoldNoSilentOverwrite(t *testing.T) {
	type cfg struct {
		Timeout int `toml:"timeout"`
	}
	rapid.Check(t, func(t *rapid.T) {
		exactVal := rapid.IntRange(1, 1000).Draw(t, "exact_val")
		foldVals := []int{
			rapid.IntRange(1001, 2000).Draw(t, "fold1_val"),
			rapid.IntRange(2001, 3000).Draw(t, "fold2_val"),
		}
		foldedKeys := drawDistinctCaseFoldedKeys(t, "timeout", 2)

		type kv struct {
			k string
			v int
		}
		entries := []kv{
			{k: "timeout", v: exactVal},
			{k: foldedKeys[0], v: foldVals[0]},
			{k: foldedKeys[1], v: foldVals[1]},
		}
		perm := rapid.Permutation(entries).Draw(t, "perm_exact")
		var doc strings.Builder
		for _, e := range perm {
			fmt.Fprintf(&doc, "%s = %d\n", e.k, e.v)
		}
		var out cfg
		md, err := Decode(doc.String(), &out)
		if err != nil {
			t.Fatalf("Decode(exact+folded): %v\ndoc:\n%s", err, doc.String())
		}
		if out.Timeout != exactVal {
			t.Fatalf("exact match overwritten: got %d, want %d\ndoc:\n%s", out.Timeout, exactVal, doc.String())
		}
		var undec []string
		for _, k := range md.Undecoded() {
			undec = append(undec, k.String())
		}
		slices.Sort(undec)
		wantUndec := slices.Clone(foldedKeys)
		slices.Sort(wantUndec)
		if !slices.Equal(undec, wantUndec) {
			t.Fatalf("exact+folded Undecoded = %v, want %v", undec, wantUndec)
		}

		noExactEntries := []kv{
			{k: foldedKeys[0], v: foldVals[0]},
			{k: foldedKeys[1], v: foldVals[1]},
		}
		permFold := rapid.Permutation(noExactEntries).Draw(t, "perm_fold")
		var docFold strings.Builder
		for _, e := range permFold {
			fmt.Fprintf(&docFold, "%s = %d\n", e.k, e.v)
		}
		var outFold cfg
		mdFold, err := Decode(docFold.String(), &outFold)
		if err != nil {
			t.Fatalf("Decode(folded-only): %v", err)
		}
		if outFold.Timeout != permFold[0].v {
			t.Fatalf("first folded key overwritten: got %d, want %d\ndoc:\n%s", outFold.Timeout, permFold[0].v, docFold.String())
		}
		var gotFoldUndec []string
		for _, k := range mdFold.Undecoded() {
			gotFoldUndec = append(gotFoldUndec, k.String())
		}
		if !slices.Equal(gotFoldUndec, []string{permFold[1].k}) {
			t.Fatalf("folded-only Undecoded = %v, want [%s]", gotFoldUndec, permFold[1].k)
		}

		var outSingle cfg
		mdSingle, err := Decode(fmt.Sprintf("%s = %d\n", foldedKeys[0], foldVals[0]), &outSingle)
		if err != nil {
			t.Fatalf("Decode(single folded): %v", err)
		}
		if outSingle.Timeout != foldVals[0] || len(mdSingle.Undecoded()) != 0 {
			t.Fatalf("single folded mismatch: out=%+v undec=%v", outSingle, mdSingle.Undecoded())
		}
	})
}

func TestPropB84547InlineArrayOfInlineTablesUndecoded(t *testing.T) {
	type item struct {
		Name string `toml:"name"`
	}
	type doc struct {
		Items []item   `toml:"items"`
		Grid  [][]item `toml:"grid"`
	}
	keyGen := rapid.StringMatching(`[a-z][a-z0-9_]{1,10}`).Filter(func(s string) bool {
		return !strings.EqualFold(s, "name")
	})
	valGen := rapid.StringMatching(`[a-zA-Z0-9_-]{1,10}`)

	rapid.Check(t, func(t *rapid.T) {
		nItems := rapid.IntRange(1, 4).Draw(t, "n_items")
		wantItemNames := make([]string, nItems)
		wantUndec := map[string]bool{}
		var itemParts []string
		for i := range nItems {
			nm := valGen.Draw(t, fmt.Sprintf("item_name_%d", i))
			wantItemNames[i] = nm
			extraKey := keyGen.Draw(t, fmt.Sprintf("item_extra_%d", i))
			extraVal := rapid.IntRange(1, 999).Draw(t, fmt.Sprintf("item_val_%d", i))
			wantUndec["items."+extraKey] = true
			itemParts = append(itemParts, fmt.Sprintf(`{ name = %q, %s = %d }`, nm, extraKey, extraVal))
		}

		gridName := valGen.Draw(t, "grid_name")
		gridExtra := keyGen.Draw(t, "grid_extra")
		wantUndec["grid."+gridExtra] = true

		src := fmt.Sprintf(
			"items = [%s]\ngrid = [[{ name = %q, %s = true }]]\n",
			strings.Join(itemParts, ", "),
			gridName,
			gridExtra,
		)

		var out doc
		md, err := Decode(src, &out)
		if err != nil {
			t.Fatalf("Decode inline table array failed: %v\nsrc:\n%s", err, src)
		}
		if len(out.Items) != nItems {
			t.Fatalf("len(Items) = %d, want %d", len(out.Items), nItems)
		}
		for i, want := range wantItemNames {
			if out.Items[i].Name != want {
				t.Fatalf("Items[%d].Name = %q, want %q", i, out.Items[i].Name, want)
			}
		}
		if len(out.Grid) != 1 || len(out.Grid[0]) != 1 || out.Grid[0][0].Name != gridName {
			t.Fatalf("Grid mismatch: %+v", out.Grid)
		}
		gotUndec := map[string]bool{}
		for _, k := range md.Undecoded() {
			gotUndec[k.String()] = true
		}
		if len(gotUndec) != len(wantUndec) {
			t.Fatalf("Undecoded keys = %v, want %v\nsrc:\n%s", gotUndec, wantUndec, src)
		}
		for k := range wantUndec {
			if !gotUndec[k] {
				t.Fatalf("missing undecoded key %q in %v", k, gotUndec)
			}
		}

		var generic map[string]any
		mdMap, err := Decode(src, &generic)
		if err != nil {
			t.Fatalf("Decode into map failed: %v", err)
		}
		if len(mdMap.Undecoded()) != 0 {
			t.Fatalf("expected 0 undecoded keys for generic map, got %v", mdMap.Undecoded())
		}
	})
}

func TestPropG50UTF8BOMAndNonLeakingScalarErrors(t *testing.T) {
	identGen := rapid.StringMatching(`[a-z][a-z0-9_]{1,8}`)
	rapid.Check(t, func(t *rapid.T) {
		sec := identGen.Draw(t, "sec")
		key := identGen.Draw(t, "key")
		prefix := rapid.StringMatching(`[a-zA-Z0-9_-]{1,8}`).Draw(t, "val_pre")
		suffix := rapid.StringMatching(`[a-zA-Z0-9_-]{1,8}`).Draw(t, "val_suf")
		interiorVal := prefix + "\uFEFF" + suffix
		doc := fmt.Sprintf("[%s]\n%s = %q\n", sec, key, interiorVal)

		var plain, withBOM, doubleBOM map[string]any
		if _, err := Decode(doc, &plain); err != nil {
			t.Fatalf("Decode plain: %v", err)
		}
		if _, err := Decode("\uFEFF"+doc, &withBOM); err != nil {
			t.Fatalf("Decode with leading UTF-8 BOM failed: %v", err)
		}
		gotSec, _ := withBOM[sec].(map[string]any)
		if gotSec == nil || gotSec[key] != interiorVal {
			t.Fatalf("BOM decode corrupted interior BOM or value: %#v", withBOM)
		}
		if _, err := Decode("\uFEFF\uFEFF"+doc, &doubleBOM); err == nil {
			t.Fatalf("Decode accepted double leading UTF-8 BOM")
		}

		sentinel := "ZZSEC" + rapid.StringMatching(`[A-Za-z0-9]{8,14}`).Draw(t, "sentinel")
		badScalar := rapid.SampledFrom([]string{
			"sk-" + sentinel + ".99",
			"tok-" + sentinel,
			"0xdead-" + sentinel,
			"2026-01-01X" + sentinel,
			"12:34:56" + sentinel,
		}).Draw(t, "bad_scalar")
		var out map[string]any
		_, err := Decode("api_key = "+badScalar+"\n", &out)
		if err == nil {
			t.Fatalf("Decode unexpectedly accepted malformed scalar %q", badScalar)
		}
		if strings.Contains(err.Error(), sentinel) {
			t.Fatalf("parse error leaked raw scalar secret %q: %v", sentinel, err)
		}
	})
}
