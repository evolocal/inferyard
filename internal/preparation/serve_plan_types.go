package preparation

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// ServePlan is the strongly typed representation of serve-plan.json (schema_version = 3).
type ServePlan struct {
	SchemaVersion    int               `json:"schema_version"`
	Argv             []string          `json:"argv" strict:"nonempty"`
	Environment      map[string]string `json:"environment" strict:"empty"`
	WorkingDirectory string            `json:"working_directory"`
	Endpoint         string            `json:"endpoint"`
	ModelPath        string            `json:"model_path"`
	ModelKind        string            `json:"model_kind"`
	ContextSize      int64             `json:"context_size" strict:"pos"`
	Family           string            `json:"family"`
	Adapter          string            `json:"adapter"`
	Local            bool              `json:"local"`
	PlanPath         string            `json:"-"`
}

var (
	servePlanModelKinds = []string{"gguf", "ninfer", "directory", "strata_pack"}
	servePlanFamilies   = []string{"llama-cpp", "mlx-lm", "omlx", "vllm", "polystrata", "strata", "ninfer"}
	servePlanAdapters   = []string{"local_openai_v1", "prism_llama_server_v1"}
)

func newServePlan(
	argv []string, environment map[string]string, workingDir string, port int,
	model, modelKind string, contextSize int, family, adapter string, local bool,
) ServePlan {
	envCopy := make(map[string]string, len(environment))
	maps.Copy(envCopy, environment)
	return ServePlan{
		SchemaVersion:    SchemaVersion,
		Argv:             append([]string(nil), argv...),
		Environment:      envCopy,
		WorkingDirectory: workingDir,
		Endpoint:         fmt.Sprintf("http://127.0.0.1:%d", port),
		ModelPath:        model,
		ModelKind:        modelKind,
		ContextSize:      int64(contextSize),
		Family:           family,
		Adapter:          adapter,
		Local:            local,
	}
}

// Clone returns a deep copy of p.
func (p ServePlan) Clone() ServePlan {
	out := p
	if p.Argv != nil {
		out.Argv = append([]string(nil), p.Argv...)
	}
	if p.Environment != nil {
		out.Environment = make(map[string]string, len(p.Environment))
		maps.Copy(out.Environment, p.Environment)
	}
	return out
}

// ToMap converts p into the canonical map[string]any wire document (including
// plan_path when set for CLI JSON envelopes).
func (p ServePlan) ToMap() map[string]any {
	doc := p.toSchemaMap()
	if p.PlanPath != "" {
		doc["plan_path"] = p.PlanPath
	}
	return doc
}

func (p ServePlan) toSchemaMap() map[string]any {
	envCopy := make(map[string]any, len(p.Environment))
	for k, v := range p.Environment {
		envCopy[k] = v
	}
	return map[string]any{
		"schema_version":    p.SchemaVersion,
		"argv":              append([]string(nil), p.Argv...),
		"environment":       envCopy,
		"working_directory": p.WorkingDirectory,
		"endpoint":          p.Endpoint,
		"model_path":        p.ModelPath,
		"model_kind":        p.ModelKind,
		"context_size":      int(p.ContextSize),
		"family":            p.Family,
		"adapter":           p.Adapter,
		"local":             p.Local,
	}
}

// ValidateLoopbackEndpoint verifies that raw is an http:// loopback origin with an explicit valid port.
func ValidateLoopbackEndpoint(raw string) bool {
	if raw == "" || strings.ContainsRune(raw, 0) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || raw != "http://"+u.Host {
		return false
	}
	var portStr string
	switch {
	case strings.HasPrefix(u.Host, "127.0.0.1:"):
		portStr = strings.TrimPrefix(u.Host, "127.0.0.1:")
	case strings.HasPrefix(u.Host, "localhost:"):
		portStr = strings.TrimPrefix(u.Host, "localhost:")
	case strings.HasPrefix(u.Host, "[::1]:"):
		portStr = strings.TrimPrefix(u.Host, "[::1]:")
	default:
		return false
	}
	if portStr == "" || strings.HasPrefix(portStr, "0") {
		return false
	}
	for i := range len(portStr) {
		if portStr[i] < '0' || portStr[i] > '9' {
			return false
		}
	}
	port, err := strconv.Atoi(portStr)
	return err == nil && port >= 1 && port <= 65535
}

// Validate checks ServePlan semantic invariants against the serve_plan v3 contract.
func (p ServePlan) Validate() error {
	if p.SchemaVersion != SchemaVersion ||
		len(p.Argv) == 0 ||
		p.Environment == nil ||
		p.WorkingDirectory == "" ||
		p.ModelPath == "" ||
		p.ContextSize <= 0 ||
		!slices.Contains(servePlanModelKinds, p.ModelKind) ||
		!slices.Contains(servePlanFamilies, p.Family) ||
		!slices.Contains(servePlanAdapters, p.Adapter) ||
		!ValidateLoopbackEndpoint(p.Endpoint) {
		return errors.New("invalid serve plan fields")
	}
	for _, arg := range p.Argv {
		if arg == "" {
			return errors.New("invalid serve plan fields")
		}
	}
	return nil
}

// ServePlanFromMap converts a map[string]any serve plan directly into a ServePlan without JSON marshaling.
func ServePlanFromMap(doc map[string]any) (ServePlan, error) {
	if doc == nil {
		return ServePlan{}, errors.New("serve plan has invalid argv")
	}
	argv, ok := stringSliceFromAny(doc["argv"])
	if !ok || len(argv) == 0 {
		return ServePlan{}, errors.New("serve plan has invalid argv")
	}
	env := make(map[string]string)
	switch m := doc["environment"].(type) {
	case map[string]string:
		maps.Copy(env, m)
	case map[string]any:
		for k, v := range m {
			if s, ok := v.(string); ok {
				env[k] = s
			} else if v != nil {
				env[k] = fmt.Sprint(v)
			}
		}
	}
	sv, _ := strictInt(doc["schema_version"])
	if sv == 0 {
		sv = SchemaVersion
	}
	ctxSize, _ := strictInt(doc["context_size"])
	local, _ := doc["local"].(bool)
	return ServePlan{
		SchemaVersion:    int(sv),
		Argv:             argv,
		Environment:      env,
		WorkingDirectory: strVal(doc["working_directory"]),
		Endpoint:         strVal(doc["endpoint"]),
		ModelPath:        strVal(doc["model_path"]),
		ModelKind:        strVal(doc["model_kind"]),
		ContextSize:      ctxSize,
		Family:           strVal(doc["family"]),
		Adapter:          strVal(doc["adapter"]),
		Local:            local,
		PlanPath:         strVal(doc["plan_path"]),
	}, nil
}
