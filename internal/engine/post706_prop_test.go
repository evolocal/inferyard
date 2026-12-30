package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"pgregory.net/rapid"
)

func propFlagValue(args []string, flag string) (string, bool) {
	for i := 0; i < len(args); i++ {
		if args[i] == flag && i+1 < len(args) {
			return args[i+1], true
		}
		if v, ok := strings.CutPrefix(args[i], flag+"="); ok {
			return v, true
		}
	}
	return "", false
}

func propGCD(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func propValidSplashAlias(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) || r == '\\' || r == '%' || r == '?' || r == '#' {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func TestPropParseByteSizeAndAsInt64OverflowBounds(t *testing.T) {
	type unitSpec struct {
		suffix string
		mult   float64
	}
	units := []unitSpec{
		{"", 1}, {"B", 1}, {"KB", 1024}, {"KiB", 1024},
		{"MB", 1024 * 1024}, {"MiB", 1024 * 1024},
		{"GB", 1024 * 1024 * 1024}, {"GiB", 1024 * 1024 * 1024},
		{"TB", 1024 * 1024 * 1024 * 1024}, {"TiB", 1024 * 1024 * 1024 * 1024},
	}
	const limit = float64(1 << 63)

	rapid.Check(t, func(rt *rapid.T) {
		u := rapid.SampledFrom(units).Draw(rt, "unit")
		val := rapid.Float64Range(0, 1e6).Draw(rt, "val")
		numText := strconv.FormatFloat(val, 'f', 4, 64)
		raw := "  " + numText + " " + u.suffix + "  "
		if rapid.Bool().Draw(rt, "lowerUnit") {
			raw = strings.ToLower(raw)
		}
		parsedVal, _ := strconv.ParseFloat(numText, 64)
		wantBytes := parsedVal * u.mult
		got, ok := parseByteSize(raw)
		if wantBytes >= limit {
			if ok {
				rt.Fatalf("parseByteSize(%q) accepted overflow %v", raw, got)
			}
		} else if !ok || math.IsNaN(got) || math.IsInf(got, 0) || got < 0 || got >= limit || math.Abs(got-wantBytes) > math.Max(1e-6, wantBytes*1e-12) {
			rt.Fatalf("parseByteSize(%q) = (%v, %v), want %v", raw, got, ok, wantBytes)
		}

		overflowStr := fmt.Sprintf("1e%d%s", rapid.IntRange(20, 308).Draw(rt, "overflowExp"), u.suffix)
		if b, ok := parseByteSize(overflowStr); ok {
			rt.Fatalf("parseByteSize(%q) must reject overflow/Inf, got %v", overflowStr, b)
		}
		badSize := rapid.SampledFrom([]string{
			"", "   ", "-1", "-10GiB", "NaN", "NaN B", "+Inf", "Inf GiB", "-Inf MiB",
			"9223372036854775808", "9223372036854775808 B", "8388608 TiB", "1e308 GiB", "abcGiB",
		}).Draw(rt, "badSize")
		if b, ok := parseByteSize(badSize); ok {
			rt.Fatalf("parseByteSize(%q) must fail, got %v", badSize, b)
		}

		exactInt := rapid.Int64Range(-(1 << 52), 1<<52).Draw(rt, "exactInt")
		if n, ok := asInt64(float64(exactInt)); !ok || n != exactInt {
			rt.Fatalf("asInt64(float64(%d)) = (%d, %v)", exactInt, n, ok)
		}
		if n, ok := asInt64(exactInt); !ok || n != exactInt {
			rt.Fatalf("asInt64(int64(%d)) = (%d, %v)", exactInt, n, ok)
		}
		if n, ok := asInt64(json.Number(strconv.FormatInt(exactInt, 10))); !ok || n != exactInt {
			rt.Fatalf("asInt64(json.Number(%d)) = (%d, %v)", exactInt, n, ok)
		}
		fracVal := float64(rapid.Int64Range(-10000, 10000).Draw(rt, "fracBase")) + rapid.Float64Range(0.01, 0.99).Draw(rt, "fracPart")
		if n, ok := asInt64(fracVal); ok {
			rt.Fatalf("asInt64(%v) must reject fractional float, got %d", fracVal, n)
		}
		badAny := rapid.SampledFrom([]any{
			math.NaN(), math.Inf(1), math.Inf(-1), float64(1 << 63), float64(1 << 64),
			-math.MaxFloat64, math.MaxFloat64, json.Number("9223372036854775808"),
			json.Number("1.5"), json.Number("NaN"), "42", true, nil,
		}).Draw(rt, "badAny")
		if n, ok := asInt64(badAny); ok {
			rt.Fatalf("asInt64(%#v) must fail, got %d", badAny, n)
		}
	})
}

func TestPropVLLMMetalSingleRegionGPUMemoryUtilization(t *testing.T) {
	drv, ok := Lookup("vllm")
	if !ok {
		t.Fatal("vllm driver not registered")
	}
	lb := drv.(LaunchArgBuilder)
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		modelDir := filepath.Join(baseTmp, "vllm_"+strconv.Itoa(seq))
		if err := os.MkdirAll(modelDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		mode := rapid.SampledFrom([]string{"layer_types", "sw_pattern", "single_layer", "uniform"}).Draw(rt, "mode")
		cfg := map[string]any{}
		target := cfg
		if rapid.Bool().Draw(rt, "nestedTextConfig") {
			tc := map[string]any{}
			cfg["text_config"] = tc
			target = tc
		}

		wantCollapse := false
		switch mode {
		case "layer_types":
			c1 := rapid.IntRange(1, 12).Draw(rt, "c1")
			c2 := rapid.IntRange(1, 12).Draw(rt, "c2")
			kvShared := rapid.IntRange(0, 4).Draw(rt, "kvShared")
			lt := make([]any, 0, c1+c2+kvShared)
			for range c1 {
				lt = append(lt, "full_attention")
			}
			for range c2 {
				lt = append(lt, "sliding_attention")
			}
			for range kvShared {
				lt = append(lt, "shared_attention")
			}
			target["layer_types"] = lt
			if kvShared > 0 {
				target["num_kv_shared_layers"] = kvShared
			}
			wantCollapse = propGCD(c1, c2) == 1
		case "sw_pattern":
			sw := rapid.IntRange(2, 8).Draw(rt, "swPattern")
			active := rapid.IntRange(sw+1, 48).Draw(rt, "activeLayers")
			kvShared := rapid.IntRange(0, 6).Draw(rt, "kvShared")
			target["num_hidden_layers"] = active + kvShared
			if kvShared > 0 {
				target["num_kv_shared_layers"] = kvShared
			}
			swKey := "sliding_window_pattern"
			if rapid.Bool().Draw(rt, "underscoreKey") {
				swKey = "_sliding_window_pattern"
			}
			target[swKey] = sw
			full := active / sw
			sliding := active - full
			wantCollapse = full > 0 && sliding > 0 && propGCD(full, sliding) == 1
		case "single_layer":
			kvShared := rapid.IntRange(0, 4).Draw(rt, "kvShared")
			target["num_hidden_layers"] = 1 + kvShared
			if kvShared > 0 {
				target["num_kv_shared_layers"] = kvShared
			}
			wantCollapse = true
		case "uniform":
			n := rapid.IntRange(2, 16).Draw(rt, "uniformCount")
			lt := make([]any, n)
			for i := range n {
				lt[i] = "full_attention"
			}
			target["layer_types"] = lt
		}

		rawCfg, _ := json.Marshal(cfg)
		if err := os.WriteFile(filepath.Join(modelDir, "config.json"), rawCfg, 0o644); err != nil {
			rt.Fatalf("write config: %v", err)
		}

		system := rapid.SampledFrom([]string{"Darwin", "darwin", "Linux", "Windows"}).Draw(rt, "system")
		backend := rapid.SampledFrom([]string{"metal", "", "cuda", "cpu"}).Draw(rt, "backend")
		standalone := rapid.Bool().Draw(rt, "standalone")
		args, err := lb.BuildLaunchArgs(LaunchArgRequest{
			ModelPath: modelDir, ServedModel: "test-model", ContextSize: 8192,
			System: system, Backend: backend, Standalone: standalone,
		})
		if err != nil {
			rt.Fatalf("BuildLaunchArgs: %v", err)
		}
		gotUtil, found := propFlagValue(args, "--gpu-memory-utilization")
		if !found {
			rt.Fatalf("missing --gpu-memory-utilization in %v", args)
		}
		wantUtil := "0.85"
		if !standalone || backend == "cpu" {
			wantUtil = "0.40"
		} else if strings.EqualFold(system, "darwin") && (backend == "" || backend == "metal") && wantCollapse {
			wantUtil = "0.70"
		}
		if gotUtil != wantUtil {
			rt.Fatalf("vllm util(sys=%q, backend=%q, standalone=%v, mode=%s, collapse=%v) = %q, want %q",
				system, backend, standalone, mode, wantCollapse, gotUtil, wantUtil)
		}
	})
}

func TestPropStandaloneMLXMaxTokensAndVLLMToolCallParser(t *testing.T) {
	mlxDrv, ok := Lookup("mlx-lm")
	if !ok {
		t.Fatal("mlx-lm driver not registered")
	}
	vllmDrv, ok := Lookup("vllm")
	if !ok {
		t.Fatal("vllm driver not registered")
	}
	mlxLB, vllmLB := mlxDrv.(LaunchArgBuilder), vllmDrv.(LaunchArgBuilder)
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		ctx1 := rapid.IntRange(-512, 262144).Draw(rt, "ctx1")
		ctx2 := rapid.IntRange(1, 262144).Draw(rt, "ctx2")
		useVLM := rapid.Bool().Draw(rt, "useVLM")

		args1, err := mlxLB.BuildLaunchArgs(LaunchArgRequest{
			ModelPath: "/models/mlx", ContextSize: ctx1, Standalone: true, UseMLXVLM: useVLM,
		})
		if err != nil {
			rt.Fatalf("mlx BuildLaunchArgs: %v", err)
		}
		rawMax1, found := propFlagValue(args1, "--max-tokens")
		if !found {
			rt.Fatalf("mlx standalone missing --max-tokens in %v", args1)
		}
		max1, err := strconv.Atoi(rawMax1)
		if err != nil || max1 <= 0 {
			rt.Fatalf("mlx invalid --max-tokens %q", rawMax1)
		}
		if ctx1 <= 0 && max1 != 8192 {
			rt.Fatalf("mlx ctx=%d got max_tokens=%d, want 8192", ctx1, max1)
		}
		if ctx1 > 0 && (max1 > ctx1 || max1 > 16384 || (ctx1 >= 4096 && max1 < 4096)) {
			rt.Fatalf("mlx ctx=%d max_tokens=%d out of bounds", ctx1, max1)
		}
		if _, hasTemp := propFlagValue(args1, "--temp"); hasTemp == useVLM {
			rt.Fatalf("mlx useVLM=%v hasTemp=%v in %v", useVLM, hasTemp, args1)
		}
		if ctx1 > 0 {
			args2, err := mlxLB.BuildLaunchArgs(LaunchArgRequest{ModelPath: "/models/mlx", ContextSize: ctx2, Standalone: true})
			if err != nil {
				rt.Fatalf("mlx BuildLaunchArgs ctx2: %v", err)
			}
			rawMax2, _ := propFlagValue(args2, "--max-tokens")
			max2, _ := strconv.Atoi(rawMax2)
			if ctx1 <= ctx2 && max1 > max2 {
				rt.Fatalf("mlx max_tokens not monotonic: ctx %d->%d gave %d->%d", ctx1, ctx2, max1, max2)
			}
		}

		modelDir := filepath.Join(baseTmp, "tool_"+strconv.Itoa(seq))
		if err := os.MkdirAll(modelDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		modelType := rapid.SampledFrom([]string{
			"qwen2", "qwen2_moe", "qwen2_5_vl", "qwen3", "qwen3_moe", "qwen3_vl", "qwen3_vl_moe",
			"llama", "mllama", "llama4", "mistral", "mixtral", "deepseek_v3", "gemma2", "unknown_arch",
		}).Draw(rt, "modelType")
		vocabSize := rapid.IntRange(32000, 160000).Draw(rt, "vocabSize")
		if rapid.Bool().Draw(rt, "upperModelType") {
			modelType = strings.ToUpper(modelType)
		}
		cfg := map[string]any{"model_type": modelType, "vocab_size": vocabSize}
		if rapid.Bool().Draw(rt, "inTextConfig") {
			cfg = map[string]any{"text_config": cfg}
		}
		rawCfg, _ := json.Marshal(cfg)
		if err := os.WriteFile(filepath.Join(modelDir, "config.json"), rawCfg, 0o644); err != nil {
			rt.Fatalf("write config: %v", err)
		}
		standalone := rapid.Bool().Draw(rt, "vllmStandalone")
		vArgs, err := vllmLB.BuildLaunchArgs(LaunchArgRequest{
			ModelPath: modelDir, ServedModel: "test-vllm", ContextSize: 8192,
			System: "Linux", Backend: "cuda", Standalone: standalone,
		})
		if err != nil {
			rt.Fatalf("vllm BuildLaunchArgs: %v", err)
		}
		wantParser := ""
		if standalone {
			switch strings.ToLower(modelType) {
			case "qwen2", "qwen2_moe", "qwen2_5_vl", "qwen3", "qwen3_moe", "qwen3_vl", "qwen3_vl_moe":
				wantParser = "hermes"
			case "llama", "mllama":
				if vocabSize >= 128000 {
					wantParser = "llama3_json"
				}
			case "llama4":
				wantParser = "llama4_json"
			case "mistral", "mixtral":
				wantParser = "mistral"
			case "deepseek_v3":
				wantParser = "deepseek_v3"
			}
		}
		gotParser, hasParser := propFlagValue(vArgs, "--tool-call-parser")
		hasAuto := slices.Contains(vArgs, "--enable-auto-tool-choice")
		if wantParser == "" && (hasParser || hasAuto) {
			rt.Fatalf("unexpected tool parser for type=%q vocab=%d standalone=%v: %v", modelType, vocabSize, standalone, vArgs)
		}
		if wantParser != "" && (!hasParser || !hasAuto || gotParser != wantParser) {
			rt.Fatalf("tool parser for type=%q vocab=%d got (%q, auto=%v), want %q", modelType, vocabSize, gotParser, hasAuto, wantParser)
		}
	})
}

func TestPropSplashServedModelNameSanitizationAndArgSafety(t *testing.T) {
	drv, ok := Lookup("splash")
	if !ok {
		t.Skip("splash driver not registered in this build")
	}
	lb := drv.(LaunchArgBuilder)
	extractAlias := func(args []string) (string, bool, bool) {
		for i := 0; i < len(args); i++ {
			if v, ok := strings.CutPrefix(args[i], "--served-model-name="); ok {
				return v, true, true
			}
			if args[i] == "--served-model-name" && i+1 < len(args) {
				return args[i+1], false, true
			}
		}
		return "", false, false
	}
	tricky := []string{
		"a", "Z", "0", "-", "--", ".", "..", "/", " ", "\t", "\n", "\x00", "\x1f",
		`\`, "%", "?", "#", ":", "Qwen4 35B A3B", "模型",
	}

	rapid.Check(t, func(rt *rapid.T) {
		served := rapid.String().Draw(rt, "rawServed")
		if rapid.Bool().Draw(rt, "useTricky") {
			var b strings.Builder
			for i := range rapid.IntRange(1, 10).Draw(rt, "parts") {
				b.WriteString(rapid.SampledFrom(tricky).Draw(rt, "tok_"+strconv.Itoa(i)))
			}
			served = b.String()
		}
		args, err := lb.BuildLaunchArgs(LaunchArgRequest{ModelPath: "/models/test.gguf", ServedModel: served, ContextSize: 8192})
		if err != nil {
			rt.Fatalf("splash BuildLaunchArgs(%q): %v", served, err)
		}
		alias, attached, found := extractAlias(args)
		if !found {
			return
		}
		if !propValidSplashAlias(alias) {
			rt.Fatalf("splash emitted invalid alias %q for %q (args=%v)", alias, served, args)
		}
		if strings.HasPrefix(alias, "-") != attached {
			rt.Fatalf("splash alias %q attached=%v mismatch in %v", alias, attached, args)
		}
		args2, err := lb.BuildLaunchArgs(LaunchArgRequest{ModelPath: "/models/test.gguf", ServedModel: alias, ContextSize: 8192})
		if err != nil {
			rt.Fatalf("splash idempotent BuildLaunchArgs(%q): %v", alias, err)
		}
		if alias2, _, found2 := extractAlias(args2); found2 {
			if alias2 != alias {
				rt.Fatalf("splash alias not idempotent: %q -> %q -> %q", served, alias, alias2)
			}
		} else if modelID2, _ := propFlagValue(args2, "--model"); modelID2 != alias {
			rt.Fatalf("splash alias %q became modelID %q", alias, modelID2)
		}
	})
}

func TestPropStrataHardwareSpecMinVRAM(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		name := strings.Repeat(" ", rapid.IntRange(0, 3).Draw(rt, "padL")) + "strata" + strings.Repeat(" ", rapid.IntRange(0, 3).Draw(rt, "padR"))
		if rapid.Bool().Draw(rt, "upper") {
			name = strings.ToUpper(name)
		}
		hw, ok := HardwareOf(name)
		if !ok || hw.MinVRAMMiB != 12288 {
			rt.Fatalf("HardwareOf(%q) = (%+v, %v), want MinVRAMMiB=12288", name, hw, ok)
		}
		polyHW, ok := HardwareOf("polystrata")
		if !ok || polyHW.MinVRAMMiB != 0 {
			rt.Fatalf("HardwareOf(polystrata) = (%+v, %v), want MinVRAMMiB=0", polyHW, ok)
		}
	})
}
