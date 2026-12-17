package preparation

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"

	"inferyard/internal/evidence"
)

type replaceableFlagSpec struct {
	names     []string
	canonical string
}

var (
	forbiddenCredentialFlags = map[string]bool{
		"--api-key":      true,
		"--api_key":      true,
		"--api-key-file": true,
		"-k":             true,
		"--password":     true,
		"--token":        true,
		"--auth-token":   true,
		"--bearer-token": true,
		"-hft":           true,
		"--hf-token":     true,
	}
	forbiddenPortFlags = map[string]bool{
		"--port":           true,
		"-p":               true,
		"-c":               true,
		"--ctx-size":       true,
		"--context-length": true,
		"--max-model-len":  true,
	}
	replaceableSpecs = map[string][]replaceableFlagSpec{
		"llama-cpp": {
			{[]string{"--n-gpu-layers", "-ngl", "--gpu-layers"}, "--n-gpu-layers"},
			{[]string{"--threads", "-t"}, "--threads"},
			{[]string{"--flash-attn", "-fa"}, "-fa"},
			{[]string{"--cache-type-k", "-ctk"}, "-ctk"},
			{[]string{"--cache-type-v", "-ctv"}, "-ctv"},
			{[]string{"--parallel", "-np"}, "-np"},
			{[]string{"-b", "--batch-size"}, "-b"},
			{[]string{"-ub", "--ubatch-size"}, "-ub"},
			{[]string{"--spec-draft-n-max", "--draft-max", "--draft-n", "--draft"}, "--spec-draft-n-max"},
			{[]string{"--ple", "--shard"}, "--ple"},
		},
		"vllm": {
			{[]string{"--gpu-memory-utilization"}, "--gpu-memory-utilization"},
			{[]string{"--tensor-parallel-size", "-tp"}, "--tensor-parallel-size"},
			{[]string{"--kv-cache-dtype"}, "--kv-cache-dtype"},
			{[]string{"--max-num-seqs"}, "--max-num-seqs"},
		},
		"mlx-lm": {
			{[]string{"--max-tokens"}, "--max-tokens"},
			{[]string{"--kv-bits"}, "--kv-bits"},
			{[]string{"--kv-group-size"}, "--kv-group-size"},
			{[]string{"--quantized-kv-start"}, "--quantized-kv-start"},
			{[]string{"--prefill-step-size"}, "--prefill-step-size"},
			{[]string{"--max-kv-size"}, "--max-kv-size"},
		},
		"omlx": {
			{[]string{"--max-concurrent-requests"}, "--max-concurrent-requests"},
			{[]string{"--memory-guard"}, "--memory-guard"},
			{[]string{"--memory-guard-gb"}, "--memory-guard-gb"},
			{[]string{"--hot-cache-max-size"}, "--hot-cache-max-size"},
			{[]string{"--paged-ssd-cache-max-size"}, "--paged-ssd-cache-max-size"},
			{[]string{"--paged-ssd-cache-dir"}, "--paged-ssd-cache-dir"},
			{[]string{"--base-path"}, "--base-path"},
		},
	}
)

func isIPv4LoopbackHost(host string) bool {
	trimmed := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	return trimmed == "127.0.0.1"
}

func hasEmbeddedURLCredentialsArg(arg string) (bool, error) {
	candidates := []string{arg}
	if _, rhs, hasEq := strings.Cut(arg, "="); hasEq {
		candidates = []string{rhs, arg}
	}
	var parseErr error
	for _, c := range candidates {
		if !strings.Contains(c, "://") {
			continue
		}
		u, err := url.Parse(c)
		if err != nil {
			parseErr = err
			continue
		}
		if u.User != nil {
			if u.User.Username() != "" {
				return true, nil
			}
			if pw, hasPw := u.User.Password(); hasPw && pw != "" {
				return true, nil
			}
		}
		return false, nil
	}
	return false, parseErr
}

func isCredentialArg(val string) (bool, error) {
	key, eqVal, _ := strings.Cut(strings.ToLower(val), "=")
	if forbiddenCredentialFlags[key] || strings.HasPrefix(key, "sk-") || strings.HasPrefix(eqVal, "sk-") {
		return true, nil
	}
	return hasEmbeddedURLCredentialsArg(val)
}

func validateHostArgs(args []string, lanAccess bool) error {
	if lanAccess {
		return nil
	}
	for i := 0; i < len(args); {
		tok := args[i]
		if tok == "--host" || tok == "-H" {
			if i+1 >= len(args) || !isIPv4LoopbackHost(args[i+1]) {
				return errors.New("engine_host_not_loopback")
			}
			i += 2
			continue
		}
		if strings.HasPrefix(tok, "--host=") || strings.HasPrefix(tok, "-H=") {
			_, val, _ := strings.Cut(tok, "=")
			if !isIPv4LoopbackHost(val) {
				return errors.New("engine_host_not_loopback")
			}
		}
		i++
	}
	return nil
}

// ReplaceOrAppendFlag replaces an existing CLI flag in argv[1:] or appends flag+value,
// matching node/service_args.py:replace_or_append_flag.
func ReplaceOrAppendFlag(argv []string, names []string, flag, value string) []string {
	if len(argv) == 0 {
		return []string{flag, value}
	}
	head := argv[0]
	rest := argv[1:]
	out := make([]string, 0, len(argv)+2)
	out = append(out, head)
	replaced := false
	for i := 0; i < len(rest); {
		tok := rest[i]
		key, _, hasEq := strings.Cut(tok, "=")
		if slices.Contains(names, tok) {
			if !replaced {
				out = append(out, flag, value)
				replaced = true
			}
			i += 2
			continue
		}
		if hasEq && slices.Contains(names, key) {
			if !replaced {
				out = append(out, flag, value)
				replaced = true
			}
			i++
			continue
		}
		out = append(out, tok)
		i++
	}
	if !replaced {
		out = append(out, flag, value)
	}
	return out
}

func isValueToken(tok string) bool {
	if !strings.HasPrefix(tok, "-") {
		return true
	}
	return len(tok) >= 2 && tok[1] >= '0' && tok[1] <= '9'
}

// MergeExtraServiceFlags merges extraArgs into argv, replacing known single-value engine
// flags in place, matching node/service_args.py:merge_extra_service_flags.
func MergeExtraServiceFlags(family string, argv []string, extraArgs []string) []string {
	fam := strings.ToLower(strings.TrimSpace(family))
	if fam == "" {
		fam = "llama-cpp"
	}
	specs := replaceableSpecs[fam]
	updated := append([]string(nil), argv...)
	var passthrough []string
	for i := 0; i < len(extraArgs); {
		tok := extraArgs[i]
		replaced := false
		for _, spec := range specs {
			if slices.Contains(spec.names, tok) && i+1 < len(extraArgs) && isValueToken(extraArgs[i+1]) {
				updated = ReplaceOrAppendFlag(updated, spec.names, spec.canonical, extraArgs[i+1])
				i += 2
				replaced = true
				break
			}
			if key, val, hasEq := strings.Cut(tok, "="); hasEq && slices.Contains(spec.names, key) {
				updated = ReplaceOrAppendFlag(updated, spec.names, spec.canonical, val)
				i++
				replaced = true
				break
			}
		}
		if !replaced {
			passthrough = append(passthrough, tok)
			i++
		}
	}
	return append(updated, passthrough...)
}

// FormalMLXScriptPath extracts the embedded formal mlx_server.py script path
// from a full process argv (where argv[0] is the Python interpreter).
func FormalMLXScriptPath(argv []string) (string, bool) {
	if len(argv) < 2 {
		return "", false
	}
	return formalMLXScriptPathInStartupArgs(argv[1:])
}

func formalMLXScriptPathInStartupArgs(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "-") {
			if tok == "-m" {
				return "", false
			}
			continue
		}
		norm := strings.ReplaceAll(tok, "\\", "/")
		if norm == "mlx_server.py" || strings.HasSuffix(norm, "/mlx_server.py") {
			return tok, true
		}
		return "", false
	}
	return "", false
}

// IsFormalMLXArgv reports whether argv launches the embedded formal mlx_server.py script.
func IsFormalMLXArgv(argv []string) bool {
	_, ok := FormalMLXScriptPath(argv)
	return ok
}

// IsFormalMLXStartupArgs reports whether startup args (argv[1:]) launch formal mlx_server.py.
func IsFormalMLXStartupArgs(args []string) bool {
	_, ok := formalMLXScriptPathInStartupArgs(args)
	return ok
}

// StripFormalMLXStandaloneArgs removes standalone mlx_lm.server-only flags (such as
// --max-tokens) that the formal mlx_server.py adapter does not accept.
func StripFormalMLXStandaloneArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		flag, _, hasEq := strings.Cut(tok, "=")
		norm := flag
		if strings.HasPrefix(norm, "--") {
			norm = strings.ReplaceAll(strings.ToLower(norm), "_", "-")
		}
		if norm == "--max-tokens" {
			if !hasEq && i+1 < len(args) && isValueToken(strings.TrimSpace(args[i+1])) {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// PrepareFormalMLXExtraArgs strips standalone-only flags (--max-tokens) and validates
// the remaining arguments against the formal mlx-lm tuning whitelist and constraints.
func PrepareFormalMLXExtraArgs(args []string) ([]string, error) {
	stripped := StripFormalMLXStandaloneArgs(args)
	if len(stripped) == 0 {
		return nil, nil
	}
	if err := evidence.ValidateFormalMLXExtraArgs(stripped); err != nil {
		return nil, wrapPrepError(err)
	}
	return stripped, nil
}

func rewritePolystrataLANConfig(argv []string, outDir, targetHost string) ([]string, error) {
	if len(argv) < 2 {
		return argv, nil
	}
	rest := argv[1:]
	for idx, tok := range rest {
		inline := strings.HasPrefix(tok, "--config=")
		if !inline && tok != "--config" {
			continue
		}
		srcRaw := ""
		if inline {
			_, srcRaw, _ = strings.Cut(tok, "=")
		} else if idx+1 < len(rest) {
			srcRaw = rest[idx+1]
		}
		trimmed := strings.TrimSpace(srcRaw)
		if trimmed == "" || !isRegularFile(trimmed) {
			return argv, nil
		}
		rawBytes, err := os.ReadFile(trimmed)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(strings.NewReader(string(rawBytes)))
		dec.UseNumber()
		var decoded any
		if err := dec.Decode(&decoded); err != nil {
			return nil, err
		}
		doc, ok := decoded.(map[string]any)
		if !ok || doc == nil {
			return argv, nil
		}
		doc["host"] = targetHost
		dst, err := writeAtomicJSON(context.Background(), outDir, "polystrata-lan-config.json", doc)
		if err != nil {
			return nil, err
		}
		newRest := append([]string(nil), rest...)
		if inline {
			newRest[idx] = "--config=" + dst
		} else {
			newRest[idx+1] = dst
		}
		out := make([]string, 0, len(argv))
		out = append(out, argv[0])
		return append(out, newRest...), nil
	}
	return argv, nil
}
