package config

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func propDrawCredentialValue(rt *rapid.T) string {
	kind := rapid.SampledFrom([]string{
		"sk-", "hf_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_",
		"sb_publishable_", "sb_secret_", "tskey-", "akia", "jwt", "bearer", "urlcred",
	}).Draw(rt, "credKind")
	body := rapid.StringMatching(`[A-Za-z0-9_-]{8,16}`).Draw(rt, "credBody")
	switch kind {
	case "akia":
		return "AKIA" + rapid.StringMatching(`[0-9A-Z]{8,16}`).Draw(rt, "akiaBody")
	case "jwt":
		p1 := rapid.StringMatching(`[A-Za-z0-9_-]{4,10}`).Draw(rt, "jwt1")
		p2 := rapid.StringMatching(`[A-Za-z0-9_-]{3,10}`).Draw(rt, "jwt2")
		p3 := rapid.StringMatching(`[A-Za-z0-9_-]{3,10}`).Draw(rt, "jwt3")
		return "eyJ" + p1 + "." + p2 + "." + p3
	case "bearer":
		return "Bearer " + body
	case "urlcred":
		return "https://user:" + body + "@127.0.0.1:8080/v1"
	default:
		return kind + body
	}
}

func TestPropConfigRejectsExtendedPlaintextCredentials(t *testing.T) {
	base, err := LoadConfig(validFixturePath(t))
	if err != nil {
		t.Fatalf("LoadConfig fixture: %v", err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		cred := propDrawCredentialValue(rt)
		safeKey := "SAFE_" + rapid.StringMatching(`[A-Z]{3,8}`).Draw(rt, "safeKey")
		safeVal := rapid.SampledFrom([]string{
			"plain-value-123",
			"eyJhbGciOiJIUzI1NiJ9",
			"127.0.0.1:8080",
			"on",
		}).Draw(rt, "safeVal")

		if err := CheckNoPlaintextCredentials(map[string]any{"args": []any{"--opt=" + cred}}); err == nil {
			rt.Fatalf("CheckNoPlaintextCredentials accepted arg %q", cred)
		}
		if err := CheckNoPlaintextCredentials(map[string]any{"args": []any{cred}}); err == nil {
			rt.Fatalf("CheckNoPlaintextCredentials accepted standalone arg %q", cred)
		}
		if err := CheckNoPlaintextCredentials(map[string]any{"env": map[string]any{safeKey: cred}}); err == nil {
			rt.Fatalf("CheckNoPlaintextCredentials accepted env %s=%q", safeKey, cred)
		}
		mcpKey := rapid.SampledFrom([]string{"mcp_servers", "mcpServers"}).Draw(rt, "mcpKey")
		mcpField := rapid.SampledFrom([]string{"headers", "env"}).Draw(rt, "mcpField")
		if err := CheckNoPlaintextCredentials(map[string]any{
			mcpKey: map[string]any{"srv": map[string]any{mcpField: map[string]any{safeKey: cred}}},
		}); err == nil {
			rt.Fatalf("CheckNoPlaintextCredentials accepted %s.%s credential %q", mcpKey, mcpField, cred)
		}
		if err := CheckNoPlaintextCredentials(map[string]any{
			"args": []any{"--opt=" + safeVal},
			"env":  map[string]any{safeKey: safeVal},
		}); err != nil {
			rt.Fatalf("CheckNoPlaintextCredentials rejected benign payload: %v", err)
		}

		if err := validateEnvMap(map[string]any{safeKey: cred}); err == nil {
			rt.Fatalf("validateEnvMap accepted credential %s=%q", safeKey, cred)
		}
		if err := validateEnvMap(map[string]any{safeKey: safeVal}); err != nil {
			rt.Fatalf("validateEnvMap rejected benign %s=%q: %v", safeKey, safeVal, err)
		}

		badCfg := deepCopyMap(base)
		eng := badCfg["engine"].(map[string]any)
		if rapid.Bool().Draw(rt, "inlineArg") {
			eng["startup_args"] = []any{"--custom=" + cred}
		} else {
			eng["startup_args"] = []any{cred}
		}
		if err := ValidateRuntimeConfig(badCfg); err == nil {
			rt.Fatalf("ValidateRuntimeConfig accepted credential arg %q", cred)
		}

		goodCfg := deepCopyMap(base)
		goodCfg["engine"].(map[string]any)["startup_args"] = []any{"--custom=" + safeVal}
		if err := ValidateRuntimeConfig(goodCfg); err != nil {
			rt.Fatalf("ValidateRuntimeConfig rejected benign arg %q: %v", safeVal, err)
		}
	})
}

type propSkipResult struct {
	skipPos  int64
	skipErr  error
	finalPos int64
	sentinel uint64
	finalErr error
}

func propRunSlowStringArray(ctx context.Context, path string, bufSize int, bound int64) propSkipResult {
	f, err := os.Open(path)
	if err != nil {
		return propSkipResult{skipErr: err}
	}
	defer f.Close()
	r := &ggufReader{ctx: ctx, f: f, br: bufio.NewReaderSize(f, bufSize), bound: bound}
	itemKind, count := r.u32(), r.u64()
	if r.err != nil {
		return propSkipResult{skipPos: r.pos, skipErr: r.err}
	}
	if count > ggufMaxArrayItems || itemKind != 8 {
		return propSkipResult{skipPos: r.pos, skipErr: errors.New("unsupported_gguf_array")}
	}
	for i := range count {
		if i&255 == 0 && r.checkCanceled() {
			return propSkipResult{skipPos: r.pos, skipErr: r.err}
		}
		if r.readString(false); r.err != nil {
			return propSkipResult{skipPos: r.pos, skipErr: r.err}
		}
	}
	res := propSkipResult{skipPos: r.pos, skipErr: r.err}
	res.sentinel = r.u64()
	res.finalPos = r.pos
	res.finalErr = r.err
	return res
}

func propRunFastStringArray(ctx context.Context, path string, bufSize int, bound int64) propSkipResult {
	f, err := os.Open(path)
	if err != nil {
		return propSkipResult{skipErr: err}
	}
	defer f.Close()
	r := &ggufReader{ctx: ctx, f: f, br: bufio.NewReaderSize(f, bufSize), bound: bound}
	r.readValue(9, false)
	res := propSkipResult{skipPos: r.pos, skipErr: r.err}
	if r.err != nil {
		return res
	}
	res.sentinel = r.u64()
	res.finalPos = r.pos
	res.finalErr = r.err
	return res
}

func TestPropGGUFSkipStringArrayDifferentialEquivalence(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		bufSize := rapid.SampledFrom([]int{16, 17, 23, 32, 64, 128, 512, 4096, ggufReadBufferSize}).Draw(rt, "bufSize")
		var count int
		if rapid.Bool().Draw(rt, "crossBatch256") {
			count = rapid.IntRange(257, 320).Draw(rt, "largeCount")
		} else {
			count = rapid.IntRange(0, 40).Draw(rt, "smallCount")
		}

		var payload bytes.Buffer
		_ = binary.Write(&payload, binary.LittleEndian, uint32(8))
		_ = binary.Write(&payload, binary.LittleEndian, uint64(count))
		for i := range count {
			var strLen int
			if i == count/2 && rapid.Bool().Draw(rt, "includeLongStr") {
				strLen = rapid.IntRange(bufSize+1, bufSize+128).Draw(rt, "longLen")
			} else {
				strLen = rapid.IntRange(0, 24).Draw(rt, "sLen_"+strconv.Itoa(i))
			}
			_ = binary.Write(&payload, binary.LittleEndian, uint64(strLen))
			for j := range strLen {
				payload.WriteByte(byte('a' + (i+j)%26))
			}
		}
		arrayEnd := payload.Len()
		const wantSentinel uint64 = 0xfeedfacecafebeef
		_ = binary.Write(&payload, binary.LittleEndian, wantSentinel)

		raw := payload.Bytes()
		mode := rapid.SampledFrom([]string{"valid", "valid", "truncate", "tight_bound", "oversize_len", "canceled"}).Draw(rt, "mode")
		ctx := context.Background()
		bound := int64(len(raw))

		switch mode {
		case "truncate":
			if arrayEnd > 12 {
				cut := rapid.IntRange(12, arrayEnd-1).Draw(rt, "cut")
				raw = raw[:cut]
				bound = int64(len(raw))
			}
		case "tight_bound":
			if arrayEnd > 12 {
				bound = int64(rapid.IntRange(12, arrayEnd-1).Draw(rt, "tightBound"))
			}
		case "oversize_len":
			var bad bytes.Buffer
			_ = binary.Write(&bad, binary.LittleEndian, uint32(8))
			_ = binary.Write(&bad, binary.LittleEndian, uint64(2))
			_ = binary.Write(&bad, binary.LittleEndian, uint64(2))
			bad.WriteString("ok")
			_ = binary.Write(&bad, binary.LittleEndian, ggufMaxStringBytes+1)
			raw = bad.Bytes()
			bound = int64(ggufMaxStringBytes) + 1024
		case "canceled":
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(context.Background())
			cancel()
		}

		p := filepath.Join(baseTmp, "arr_"+strconv.Itoa(seq)+".bin")
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			rt.Fatalf("write payload: %v", err)
		}

		slow := propRunSlowStringArray(ctx, p, bufSize, bound)
		fast := propRunFastStringArray(ctx, p, bufSize, bound)

		if (slow.skipErr == nil) != (fast.skipErr == nil) {
			rt.Fatalf("mode=%s buf=%d count=%d skipErr mismatch: slow=(pos=%d,err=%v) fast=(pos=%d,err=%v)",
				mode, bufSize, count, slow.skipPos, slow.skipErr, fast.skipPos, fast.skipErr)
		}
		if slow.skipErr != nil {
			if slow.skipErr.Error() != fast.skipErr.Error() {
				rt.Fatalf("mode=%s buf=%d skipErr text mismatch: slow=%q fast=%q", mode, bufSize, slow.skipErr.Error(), fast.skipErr.Error())
			}
			if fast.skipPos > bound {
				rt.Fatalf("mode=%s buf=%d fast skipPos=%d exceeded bound=%d", mode, bufSize, fast.skipPos, bound)
			}
			return
		}
		if slow.skipPos != fast.skipPos || slow.finalPos != fast.finalPos || (slow.finalErr == nil) != (fast.finalErr == nil) {
			rt.Fatalf("mode=%s buf=%d post-skip mismatch: slow=%+v fast=%+v", mode, bufSize, slow, fast)
		}
		if slow.finalErr == nil && (slow.sentinel != fast.sentinel || fast.sentinel != wantSentinel) {
			rt.Fatalf("mode=%s buf=%d sentinel mismatch: slow=%#x fast=%#x", mode, bufSize, slow.sentinel, fast.sentinel)
		}
	})
}

func TestPropIsAuxiliaryGGUFPathShardQuantAndMetadata(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	auxStems := []string{"mmproj", "imatrix", "lora-adapter"}
	auxPrefixes := []string{"mtp-", "mmproj-", "eagle3-", "dspark-", "dflash-", "draft-", "lora-adapter-"}
	auxSuffixes := []string{"-mmproj", "-eagle3", "-draft", "-lora"}
	auxMiddles := []string{"-mmproj-", "-eagle3-", "-draft-", "-lora-"}
	quantTokens := []string{"Q4_K_M", "Q8_0", "IQ4_XS", "TQ2_0", "F16", "BF16", "FP16", "MXFP4", "NVFP4"}

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		sep := rapid.SampledFrom([]string{"/", `\`}).Draw(rt, "sep")
		modelBase := rapid.StringMatching(`[a-z][a-z0-9]{2,8}`).Draw(rt, "modelBase")
		shard := ""
		if rapid.Bool().Draw(rt, "sharded") {
			shard = "-" + rapid.StringMatching(`[0-9]{5}`).Draw(rt, "shardIdx") + "-of-00004"
		}
		applyCase := func(s string) string {
			if rapid.Bool().Draw(rt, "upper_"+s) {
				return strings.ToUpper(s)
			}
			return s
		}

		kind := rapid.SampledFrom([]string{
			"mtp_dir", "exact_stem", "prefix", "suffix", "middle",
			"imatrix_no_quant", "imatrix_with_quant", "normal_model", "meta_type", "meta_clip",
		}).Draw(rt, "kind")

		switch kind {
		case "mtp_dir":
			p := applyCase("models") + sep + applyCase("mtp") + sep + modelBase + shard + ".gguf"
			if !IsAuxiliaryGGUF(p, nil, nil) {
				rt.Fatalf("IsAuxiliaryGGUF(%q) = false, want true", p)
			}
		case "exact_stem":
			st := rapid.SampledFrom(auxStems).Draw(rt, "st")
			p := "models" + sep + applyCase(st+shard+".gguf")
			if !IsAuxiliaryGGUF(p, nil, nil) {
				rt.Fatalf("IsAuxiliaryGGUF(%q) = false, want true", p)
			}
		case "prefix":
			pfx := rapid.SampledFrom(auxPrefixes).Draw(rt, "pfx")
			p := "models" + sep + applyCase(pfx+modelBase+shard+".gguf")
			if !IsAuxiliaryGGUF(p, nil, nil) {
				rt.Fatalf("IsAuxiliaryGGUF(%q) = false, want true", p)
			}
		case "suffix":
			sfx := rapid.SampledFrom(auxSuffixes).Draw(rt, "sfx")
			p := "models" + sep + applyCase(modelBase+sfx+shard+".gguf")
			if !IsAuxiliaryGGUF(p, nil, nil) {
				rt.Fatalf("IsAuxiliaryGGUF(%q) = false, want true", p)
			}
		case "middle":
			mid := rapid.SampledFrom(auxMiddles).Draw(rt, "mid")
			p := "models" + sep + applyCase(modelBase+mid+"v2"+shard+".gguf")
			if !IsAuxiliaryGGUF(p, nil, nil) {
				rt.Fatalf("IsAuxiliaryGGUF(%q) = false, want true", p)
			}
		case "imatrix_no_quant":
			pos := rapid.SampledFrom([]string{"imatrix-" + modelBase, modelBase + "-imatrix", modelBase + "-imatrix-cal"}).Draw(rt, "imPos")
			p := "models" + sep + applyCase(pos+shard+".gguf")
			if !IsAuxiliaryGGUF(p, nil, nil) {
				rt.Fatalf("IsAuxiliaryGGUF(%q) = false, want true", p)
			}
		case "imatrix_with_quant":
			q := rapid.SampledFrom(quantTokens).Draw(rt, "qTok")
			pos := rapid.SampledFrom([]string{
				modelBase + "-imatrix-" + q,
				modelBase + "-" + q + "-imatrix",
				"imatrix-" + modelBase + "-" + q,
			}).Draw(rt, "imQPos")
			p := "models" + sep + applyCase(pos+shard+".gguf")
			if IsAuxiliaryGGUF(p, nil, nil) {
				rt.Fatalf("IsAuxiliaryGGUF(%q) = true, want false for quantized model", p)
			}
		case "normal_model":
			q := rapid.SampledFrom(quantTokens).Draw(rt, "nqTok")
			p := "models" + sep + modelBase + "-" + q + shard + ".gguf"
			meta := map[string]any{"general.type": "model", "general.architecture": "qwen3", "qwen3.block_count": int64(32)}
			tc := int64(200)
			if IsAuxiliaryGGUF(p, meta, &tc) {
				rt.Fatalf("IsAuxiliaryGGUF(%q) = true, want false", p)
			}
		case "meta_type":
			gtype := rapid.SampledFrom([]string{"projector", "adapter", "imatrix", "PROJECTOR", " Adapter "}).Draw(rt, "gtype")
			p := filepath.Join(baseTmp, "meta_"+strconv.Itoa(seq)+".gguf")
			if err := os.WriteFile(p, buildSyntheticGGUF(t, 3, 12, []ggufKV{
				{"general.type", 8, gtype},
				{"general.architecture", 8, "llama"},
			}), 0o644); err != nil {
				rt.Fatalf("write gguf: %v", err)
			}
			md, err := ReadGGUFMetadata(p)
			if err != nil {
				rt.Fatalf("ReadGGUFMetadata: %v", err)
			}
			if !IsAuxiliaryGGUF(p, md, nil) {
				rt.Fatalf("IsAuxiliaryGGUF(general.type=%q) = false, want true (md=%v)", gtype, md)
			}
		case "meta_clip":
			arch := rapid.SampledFrom([]string{"clip", "CLIP", "qwen4-mtp"}).Draw(rt, "arch")
			if !IsAuxiliaryGGUF("models/base.gguf", map[string]any{"general.architecture": arch}, nil) {
				rt.Fatalf("IsAuxiliaryGGUF(arch=%q) = false, want true", arch)
			}
		}
	})
}
