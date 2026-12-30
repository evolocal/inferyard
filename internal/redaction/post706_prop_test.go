package redaction

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func drawRandomChunks(t *rapid.T, full string) []string {
	if len(full) == 0 {
		return []string{""}
	}
	numCuts := rapid.IntRange(1, min(len(full), 12)).Draw(t, "num_cuts")
	cuts := make([]int, 0, numCuts)
	for i := range numCuts {
		cuts = append(cuts, rapid.IntRange(0, len(full)).Draw(t, fmt.Sprintf("cut_%d", i)))
	}
	slices.Sort(cuts)
	var chunks []string
	prev := 0
	for _, c := range cuts {
		chunks = append(chunks, full[prev:c])
		prev = c
	}
	chunks = append(chunks, full[prev:])
	return chunks
}

func runStreamChunks(r *Redactor, chunks []string) (string, bool) {
	sr := r.Stream()
	var b strings.Builder
	for _, ch := range chunks {
		b.WriteString(sr.Feed(ch, false))
	}
	b.WriteString(sr.Feed("", true))
	return b.String(), sr.Changed()
}

func TestPropB84541StreamRedactorChunkEquivalence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		useUTF8 := rapid.Bool().Draw(t, "utf8")
		var s1, s2, s3 string
		if useUTF8 {
			base := "密钥-" + rapid.StringMatching(`[a-z0-9]{2,5}`).Draw(t, "u_base")
			s1 = base
			s2 = base + "-" + rapid.StringMatching(`[a-z0-9]{2,5}`).Draw(t, "u_ext1")
			s3 = s2 + "-" + rapid.StringMatching(`[a-z0-9]{2,5}`).Draw(t, "u_ext2")
		} else {
			base := "sk-" + rapid.StringMatching(`[a-z0-9]{2,5}`).Draw(t, "a_base")
			s1 = base
			s2 = base + rapid.StringMatching(`[a-z0-9]{2,5}`).Draw(t, "a_ext1")
			s3 = s2 + rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(t, "a_ext2")
		}
		secrets := []string{s1, s2, s3}
		noiseGen := rapid.SampledFrom([]string{" ", "header=", "x", "!", "前缀", "后缀", "y", "\n"})
		nParts := rapid.IntRange(1, 7).Draw(t, "n_parts")
		var fb strings.Builder
		for i := range nParts {
			choice := rapid.IntRange(0, 5).Draw(t, fmt.Sprintf("part_%d", i))
			switch choice {
			case 0:
				fb.WriteString(s3)
			case 1:
				fb.WriteString(s2)
			case 2:
				fb.WriteString(s1)
			case 3:
				cut := rapid.IntRange(1, len(s3)-1).Draw(t, fmt.Sprintf("partial_%d", i))
				fb.WriteString(s3[:cut])
			default:
				fb.WriteString(noiseGen.Draw(t, fmt.Sprintf("noise_%d", i)))
			}
		}
		full := fb.String()

		batchR := NewRedactor(secrets...)
		wantBatch := batchR.Text(full)

		singleR := NewRedactor(secrets...)
		wantSingle := singleR.Stream().Feed(full, true)
		if wantSingle != wantBatch {
			t.Fatalf("single-chunk stream %q != batch %q for secrets=%v input=%q", wantSingle, wantBatch, secrets, full)
		}

		chunks := drawRandomChunks(t, full)
		streamR := NewRedactor(secrets...)
		gotStream, streamChanged := runStreamChunks(streamR, chunks)
		if gotStream != wantBatch {
			t.Fatalf("stream chunks %q != batch %q for secrets=%v chunks=%q", gotStream, wantBatch, secrets, chunks)
		}
		if streamChanged != (wantBatch != full) {
			t.Fatalf("streamChanged=%v want %v for input=%q", streamChanged, wantBatch != full, full)
		}

		splitAtShort := len(s1)
		if strings.HasPrefix(full, s3) && splitAtShort < len(full) {
			edgeR := NewRedactor(secrets...)
			gotEdge, _ := runStreamChunks(edgeR, []string{full[:splitAtShort], full[splitAtShort:]})
			if gotEdge != wantBatch {
				t.Fatalf("exact prefix boundary split=%d got %q want %q", splitAtShort, gotEdge, wantBatch)
			}
		}

		arbSecrets := rapid.SliceOfN(rapid.StringMatching(`[a-z0-9_]{1,6}`), 1, 4).Draw(t, "arb_secrets")
		arbInput := rapid.StringMatching(`[a-z0-9_ !]{0,28}`).Draw(t, "arb_input")
		arbChunks := drawRandomChunks(t, arbInput)
		refOut := NewRedactor(arbSecrets...).Stream().Feed(arbInput, true)
		gotArb, _ := runStreamChunks(NewRedactor(arbSecrets...), arbChunks)
		if gotArb != refOut {
			t.Fatalf("arbitrary chunk invariance violated: secrets=%v chunks=%q got=%q want=%q", arbSecrets, arbChunks, gotArb, refOut)
		}
	})
}

func TestPropB84541JSONAndEscapedAuthRedaction(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		secret := "sec" + rapid.StringMatching(`[A-Za-z0-9_-]{8,16}`).Draw(t, "secret")
		hdr := rapid.SampledFrom([]string{"Authorization", "Proxy-Authorization", "X-API-Key", "apikey"}).Draw(t, "hdr")
		scheme := rapid.SampledFrom([]string{"Bearer", "Basic", "Token"}).Draw(t, "scheme")
		cases := []string{
			fmt.Sprintf(`{"%s": "%s %s"}`, hdr, scheme, secret),
			fmt.Sprintf(`{'%s': '%s'}`, hdr, secret),
			fmt.Sprintf(`\"%s\": \"%s\"`, hdr, secret),
			fmt.Sprintf(`Authorization: \"%s\"`, secret),
			fmt.Sprintf(`Authorization: \"%s %s\"`, scheme, secret),
			fmt.Sprintf(`--api-key=\"%s\"`, secret),
		}
		for _, sample := range cases {
			got := RedactSensitiveText(sample)
			if strings.Contains(got, secret) {
				t.Fatalf("RedactSensitiveText(%q) leaked %q -> %q", sample, secret, got)
			}
		}
	})
}

func TestPropB85101RedactSensitiveTextExtendedTokens(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tskey := "tskey-" + rapid.StringMatching(`[A-Za-z0-9_-]{8,20}`).Draw(t, "tskey")
		sbPub := "sb_publishable_" + rapid.StringMatching(`[A-Za-z0-9_-]{8,20}`).Draw(t, "sb_pub")
		sbSec := "sb_secret_" + rapid.StringMatching(`[A-Za-z0-9_-]{8,20}`).Draw(t, "sb_sec")
		awsKey := "AKIA" + rapid.StringMatching(`[0-9A-Z]{8,16}`).Draw(t, "aws")
		jwt := "eyJ" + rapid.StringMatching(`[A-Za-z0-9_-]{4,12}`).Draw(t, "jwt1") + "." +
			rapid.StringMatching(`[A-Za-z0-9_-]{3,12}`).Draw(t, "jwt2") + "." +
			rapid.StringMatching(`[A-Za-z0-9_-]{3,12}`).Draw(t, "jwt3")
		plainB64 := "eyJ" + rapid.StringMatching(`[A-Za-z0-9_-]{6,14}`).Draw(t, "plain_b64")

		delim := rapid.SampledFrom([]string{" ", "=", `"`, ":", "\n", ",", "("}).Draw(t, "delim")
		for _, tok := range []string{tskey, sbPub, sbSec, awsKey, jwt} {
			line := "ctx" + delim + tok + " keep=" + plainB64
			got := RedactSensitiveText(line)
			if strings.Contains(got, tok) {
				t.Fatalf("RedactSensitiveText(%q) leaked extended token %q -> %q", line, tok, got)
			}
			if !strings.Contains(got, plainB64) {
				t.Fatalf("RedactSensitiveText(%q) falsely redacted plain base64 %q -> %q", line, plainB64, got)
			}
		}
	})
}

func TestPropB85101CredentialPredicates(t *testing.T) {
	prefixes := []string{
		"sk-", "hf_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_",
		"tskey-", "sb_publishable_", "sb_secret_",
	}
	rapid.Check(t, func(t *rapid.T) {
		prefix := rapid.SampledFrom(prefixes).Draw(t, "prefix")
		tailPattern := `[0-9A-Z][A-Za-z0-9_]{7,15}`
		if strings.HasSuffix(prefix, "-") || strings.HasPrefix(prefix, "sb_") {
			tailPattern = `[A-Za-z0-9_-]{8,16}`
		}
		prefTok := prefix + rapid.StringMatching(tailPattern).Draw(t, "pref_tail")
		awsTok := "AKIA" + rapid.StringMatching(`[0-9A-Z]{8,16}`).Draw(t, "aws_tok")
		jwtTok := "eyJ" + rapid.StringMatching(`[A-Za-z0-9_-]{4,10}`).Draw(t, "j1") + "." +
			rapid.StringMatching(`[A-Za-z0-9_-]{3,10}`).Draw(t, "j2") + "." +
			rapid.StringMatching(`[A-Za-z0-9_-]{3,10}`).Draw(t, "j3")

		delim := rapid.SampledFrom([]string{"=", " ", `"`, "'", ",", ";"}).Draw(t, "ctx_delim")
		for _, tok := range []string{prefTok, awsTok, jwtTok} {
			got := RedactSensitiveText("key" + delim + tok)
			if strings.Contains(got, tok) || !strings.Contains(got, "***") {
				t.Fatalf("RedactSensitiveText missed credential token %q -> %q", tok, got)
			}
		}

		bearerTok := rapid.StringMatching(`[A-Za-z0-9._-]{4,16}`).Draw(t, "bearer_val")
		bearerWord := rapid.SampledFrom([]string{"Bearer", "bearer", "BEARER"}).Draw(t, "bearer_word")
		if got := RedactSensitiveText(bearerWord + " " + bearerTok); strings.Contains(got, bearerTok) {
			t.Fatalf("RedactSensitiveText missed %q %q -> %q", bearerWord, bearerTok, got)
		}

		benign := rapid.SampledFrom([]string{
			"",
			"   ",
			"normal-value-123",
			"eyJ" + rapid.StringMatching(`[A-Za-z0-9_-]{6,12}`).Draw(t, "benign_b64"),
			"AKIA" + rapid.StringMatching(`[0-9A-Z]{1,7}`).Draw(t, "short_akia"),
			"tokenizer_path=/tmp/model",
		}).Draw(t, "benign")
		if got := RedactSensitiveText(benign); got != benign {
			t.Fatalf("RedactSensitiveText falsely altered benign %q -> %q", benign, got)
		}
	})
}

func TestPropG50UnicodeWordBoundariesAndLinearTime(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		val := "val" + rapid.StringMatching(`[a-z0-9]{6,12}`).Draw(t, "val")
		uniWord := rapid.SampledFrom([]string{"中", "é", "ü", "д", "α", "日", "9"}).Draw(t, "uni_word")
		uniDelim := rapid.SampledFrom([]string{"", " ", "。", "（", "：", "\n", "[", ";"}).Draw(t, "uni_delim")
		headerOrBearer := rapid.SampledFrom([]string{
			"Bearer " + val,
			"Basic " + val,
			"Authorization: " + val,
			"X-API-Key: " + val,
		}).Draw(t, "target")

		midWord := uniWord + headerOrBearer
		if got := RedactSensitiveText(midWord); got != midWord {
			t.Fatalf("Unicode word boundary broken: %q redacted to %q", midWord, got)
		}

		delimited := uniDelim + headerOrBearer
		if got := RedactSensitiveText(delimited); strings.Contains(got, val) {
			t.Fatalf("delimited %q failed to redact %q -> %q", delimited, val, got)
		}
	})

	start := time.Now()
	for _, pathological := range []string{
		strings.Repeat(`Authorization: "`, 4000),
		strings.Repeat(`Authorization: \"`, 4000),
		strings.Repeat(`Bearer `, 4000),
		strings.Repeat(`--api-key=\"`, 4000),
	} {
		_ = RedactSensitiveText(pathological)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("RedactSensitiveText took %v on pathological inputs (possible ReDoS)", elapsed)
	}
}
