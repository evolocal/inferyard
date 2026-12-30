package canonicaljson

import (
	"bytes"
	"encoding/json"
	"math"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type propZeroFlag bool

func (z propZeroFlag) IsZero() bool { return !bool(z) }

type propEmbedded struct {
	Promoted float64 `json:"promoted"`
	Shadowed string  `json:"shadow"`
}

type propNested struct {
	Score  float64     `json:"score"`
	Count  int64       `json:"count"`
	Label  string      `json:"label"`
	Number json.Number `json:"num"`
}

type propEnvelope struct {
	propEmbedded
	Shadowed    string          `json:"shadow"`
	WholeFloat  float64         `json:"whole_float"`
	NegZero     float64         `json:"neg_zero"`
	SciFloat    float64         `json:"sci_float"`
	Flag        bool            `json:"flag"`
	U64         uint64          `json:"u64"`
	Bytes       []byte          `json:"bytes"`
	Items       []int64         `json:"items"`
	Nested      propNested      `json:"nested"`
	OmitEmpty   string          `json:"omit_empty,omitempty"`
	OmitZero    propZeroFlag    `json:"omit_zero,omitzero"`
	Quoted      int             `json:"quoted,string"`
	Ignored     string          `json:"-"`
	DashLiteral string          `json:"-,"`
	When        time.Time       `json:"when"`
	Raw         json.RawMessage `json:"raw"`
}

func drawValidRFC8259Number(t *rapid.T, label string) string {
	kind := rapid.IntRange(0, 4).Draw(t, label+"_kind")
	neg := rapid.Bool().Draw(t, label+"_neg")
	sign := ""
	if neg {
		sign = "-"
	}
	switch kind {
	case 0:
		return sign + "0"
	case 1:
		return sign + rapid.StringMatching(`[1-9][0-9]{0,17}`).Draw(t, label+"_int")
	case 2:
		return sign + rapid.StringMatching(`[1-9][0-9]{19,32}`).Draw(t, label+"_bigint")
	case 3:
		intPart := rapid.OneOf(
			rapid.Just("0"),
			rapid.StringMatching(`[1-9][0-9]{0,8}`),
		).Draw(t, label+"_fint")
		fracPart := rapid.StringMatching(`[0-9]{1,8}`).Draw(t, label+"_ffrac")
		return sign + intPart + "." + fracPart
	default:
		intPart := rapid.OneOf(
			rapid.Just("0"),
			rapid.StringMatching(`[1-9][0-9]{0,6}`),
		).Draw(t, label+"_eint")
		frac := ""
		if rapid.Bool().Draw(t, label+"_hasfrac") {
			frac = "." + rapid.StringMatching(`[0-9]{1,5}`).Draw(t, label+"_efrac")
		}
		eChar := rapid.SampledFrom([]string{"e", "E"}).Draw(t, label+"_e")
		expSign := rapid.SampledFrom([]string{"", "+", "-"}).Draw(t, label+"_esign")
		expMag := rapid.IntRange(0, 200).Draw(t, label+"_emag")
		return sign + intPart + frac + eChar + expSign + strconv.Itoa(expMag)
	}
}

func drawInvalidRFC8259Number(t *rapid.T, label string) string {
	digits := rapid.StringMatching(`[0-9]{1,6}`).Draw(t, label+"_d")
	nz := rapid.StringMatching(`[1-9][0-9]{0,5}`).Draw(t, label+"_nz")
	return rapid.SampledFrom([]string{
		"",
		"-",
		"+0",
		"+" + nz,
		"+" + nz + ".5",
		"0" + digits,
		"-0" + digits,
		"00",
		"0" + nz + ".5",
		" " + nz,
		nz + " ",
		" " + nz + " ",
		"\t" + nz + "\n",
		nz + "_" + digits,
		nz + "_" + digits + ".5",
		"0x1.fp2",
		"0x" + nz,
		"." + digits,
		"-." + digits,
		nz + ".",
		"-" + nz + ".",
		nz + ".e5",
		nz + "e",
		nz + "E",
		nz + "e+",
		nz + "e-",
		"NaN",
		"nan",
		"Infinity",
		"-Infinity",
		"inf",
		"1e309",
		"-1e400",
		nz + "abc",
	}).Draw(t, label+"_bad")
}

func isOracleRFC8259Finite(s string) bool {
	n := len(s)
	if n == 0 {
		return false
	}
	i := 0
	if s[i] == '-' {
		i++
		if i == n {
			return false
		}
	}
	if s[i] == '0' {
		i++
	} else if s[i] >= '1' && s[i] <= '9' {
		i++
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return false
	}
	isFloat := false
	if i < n && s[i] == '.' {
		isFloat = true
		i++
		if i == n || s[i] < '0' || s[i] > '9' {
			return false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		isFloat = true
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if i == n || s[i] < '0' || s[i] > '9' {
			return false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i != n {
		return false
	}
	if isFloat {
		f, err := strconv.ParseFloat(s, 64)
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	_, ok := new(big.Int).SetString(s, 10)
	return ok
}

func TestPropB84522StructMapCanonicalParity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		whole := float64(rapid.IntRange(-100000, 100000).Draw(t, "whole"))
		promoted := float64(rapid.IntRange(-500, 500).Draw(t, "promoted"))
		sci := rapid.SampledFrom([]float64{
			0.0, math.Copysign(0, -1), 1.0, -1.0, 0.25, 1e-5, -1e-7, 1e16, -2.5e18, 12345.6789,
		}).Draw(t, "sci")
		negZero := math.Copysign(0, -1)
		innerScore := float64(rapid.IntRange(-50, 50).Draw(t, "inner_score"))
		if rapid.Bool().Draw(t, "frac_inner") {
			innerScore += 0.5
		}
		outerShadow := rapid.StringMatching(`[a-zA-Z0-9 <>&"'\\]{0,16}`).Draw(t, "outer_shadow")
		innerShadow := rapid.StringMatching(`[a-zA-Z0-9]{1,8}`).Draw(t, "inner_shadow")
		label := rapid.StringMatching(`[a-z0-9<>&_ -]{0,12}`).Draw(t, "label") + rapid.SampledFrom([]string{"", "中文", "\n\t"}).Draw(t, "lbl_ext")
		dashVal := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(t, "dash")
		omitStr := rapid.SampledFrom([]string{"", "present"}).Draw(t, "omit_str")
		omitZeroFlag := propZeroFlag(rapid.Bool().Draw(t, "omit_zero"))
		quoted := rapid.IntRange(-1000, 1000).Draw(t, "quoted")
		u64 := rapid.Uint64().Draw(t, "u64")
		count := rapid.Int64().Draw(t, "count")
		flag := rapid.Bool().Draw(t, "flag")
		rawBytes := rapid.SliceOfN(rapid.Byte(), 0, 12).Draw(t, "bytes")
		if rawBytes == nil {
			rawBytes = []byte{}
		}
		items := rapid.SliceOfN(rapid.Int64Range(-1000, 1000), 0, 6).Draw(t, "items")
		if items == nil {
			items = []int64{}
		}
		numStr := drawValidRFC8259Number(t, "nested_num")
		ts := time.Unix(rapid.Int64Range(0, 2000000000).Draw(t, "unix"), 0).UTC()
		rawA := float64(rapid.IntRange(-20, 20).Draw(t, "raw_a"))
		rawJSON := json.RawMessage(`{"z":` + strconv.FormatInt(rapid.Int64Range(-100, 100).Draw(t, "raw_z"), 10) + `,"a":` + strconv.FormatFloat(rawA, 'f', 1, 64) + `}`)
		rawParsed, err := ParseStrict(rawJSON)
		if err != nil {
			t.Fatalf("ParseStrict(rawJSON): %v", err)
		}

		st := propEnvelope{
			propEmbedded: propEmbedded{Promoted: promoted, Shadowed: innerShadow},
			Shadowed:     outerShadow,
			WholeFloat:   whole,
			NegZero:      negZero,
			SciFloat:     sci,
			Flag:         flag,
			U64:          u64,
			Bytes:        rawBytes,
			Items:        items,
			Nested: propNested{
				Score:  innerScore,
				Count:  count,
				Label:  label,
				Number: json.Number(numStr),
			},
			OmitEmpty:   omitStr,
			OmitZero:    omitZeroFlag,
			Quoted:      quoted,
			Ignored:     "must-be-skipped",
			DashLiteral: dashVal,
			When:        ts,
			Raw:         rawJSON,
		}

		mp := map[string]any{
			"promoted":    promoted,
			"shadow":      outerShadow,
			"whole_float": whole,
			"neg_zero":    negZero,
			"sci_float":   sci,
			"flag":        flag,
			"u64":         u64,
			"bytes":       rawBytes,
			"items":       items,
			"nested": map[string]any{
				"score": innerScore,
				"count": count,
				"label": label,
				"num":   json.Number(numStr),
			},
			"quoted": strconv.Itoa(quoted),
			"-":      dashVal,
			"when":   ts.Format(time.RFC3339Nano),
			"raw":    rawParsed,
		}
		if omitStr != "" {
			mp["omit_empty"] = omitStr
		}
		if !omitZeroFlag.IsZero() {
			mp["omit_zero"] = true
		}

		opts := Options{
			TrailingNewline:  rapid.Bool().Draw(t, "trailing_nl"),
			SpacedSeparators: rapid.Bool().Draw(t, "spaced_sep"),
		}
		bStruct, err := Marshal(st, opts)
		if err != nil {
			t.Fatalf("Marshal(struct): %v", err)
		}
		bMap, err := Marshal(mp, opts)
		if err != nil {
			t.Fatalf("Marshal(map): %v", err)
		}
		if !bytes.Equal(bStruct, bMap) {
			t.Fatalf("struct vs map canonical mismatch:\nstruct=%s\nmap   =%s", string(bStruct), string(bMap))
		}
		if !strings.Contains(string(bStruct), `"neg_zero":`) || !strings.Contains(string(bStruct), "-0.0") {
			t.Fatalf("struct encoding lost negative zero representation: %s", string(bStruct))
		}

		dStruct, err := Digest(st, opts.TrailingNewline)
		if err != nil {
			t.Fatalf("Digest(struct): %v", err)
		}
		dMap, err := Digest(mp, opts.TrailingNewline)
		if err != nil {
			t.Fatalf("Digest(map): %v", err)
		}
		if dStruct != dMap {
			t.Fatalf("Digest mismatch: struct=%s map=%s", dStruct, dMap)
		}

		dispStruct, err := MarshalDisplay(st)
		if err != nil {
			t.Fatalf("MarshalDisplay(struct): %v", err)
		}
		dispMap, err := MarshalDisplay(mp)
		if err != nil {
			t.Fatalf("MarshalDisplay(map): %v", err)
		}
		if dispStruct != dispMap {
			t.Fatalf("MarshalDisplay mismatch:\nstruct=%s\nmap   =%s", dispStruct, dispMap)
		}

		badFloat := rapid.SampledFrom([]float64{math.NaN(), math.Inf(1), math.Inf(-1)}).Draw(t, "nonfinite")
		if _, err := Marshal(struct {
			V float64 `json:"v"`
		}{V: badFloat}, Options{}); err == nil {
			t.Fatalf("Marshal(struct) accepted non-finite float %v", badFloat)
		}
	})
}

func TestPropB84522JSONNumberStrictRFC8259(t *testing.T) {
	type numBox struct {
		N json.Number `json:"n"`
	}
	rapid.Check(t, func(t *rapid.T) {
		valid := drawValidRFC8259Number(t, "valid")
		bMap, err := Marshal(map[string]any{"n": json.Number(valid)}, Options{})
		if err != nil {
			t.Fatalf("Marshal(map valid json.Number %q) failed: %v", valid, err)
		}
		bStruct, err := Marshal(numBox{N: json.Number(valid)}, Options{})
		if err != nil {
			t.Fatalf("Marshal(struct valid json.Number %q) failed: %v", valid, err)
		}
		if !bytes.Equal(bMap, bStruct) {
			t.Fatalf("valid json.Number(%q) map=%s struct=%s", valid, string(bMap), string(bStruct))
		}
		if _, err := ParseStrict(bMap); err != nil {
			t.Fatalf("canonical output %s for valid json.Number(%q) failed ParseStrict: %v", string(bMap), valid, err)
		}

		invalid := drawInvalidRFC8259Number(t, "invalid")
		if out, err := Marshal(map[string]any{"n": json.Number(invalid)}, Options{}); err == nil {
			t.Fatalf("Marshal(map) accepted invalid RFC 8259 json.Number %q -> %s", invalid, string(out))
		}
		if out, err := Marshal(numBox{N: json.Number(invalid)}, Options{}); err == nil {
			t.Fatalf("Marshal(struct) accepted invalid RFC 8259 json.Number %q -> %s", invalid, string(out))
		}

		arb := rapid.StringMatching(`[-+0-9.eE_ xXa-fA-F]{0,12}`).Draw(t, "arb")
		wantOK := isOracleRFC8259Finite(arb)
		out, err := Marshal(json.Number(arb), Options{})
		if wantOK && err != nil {
			t.Fatalf("Marshal(json.Number(%q)) failed unexpectedly: %v", arb, err)
		}
		if !wantOK && err == nil {
			t.Fatalf("Marshal(json.Number(%q)) accepted non-RFC-8259 value -> %s", arb, string(out))
		}
	})
}
