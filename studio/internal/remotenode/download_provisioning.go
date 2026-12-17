package remotenode

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

func (m *DownloadManager) runModelDownload(
	ctx context.Context, dest string, params map[string]any, progressCB provisioning.ProgressCallback,
) (int64, map[string]any) {
	rawURL := strings.TrimSpace(stringField(params, "source_url"))
	rewritten := provisioning.RewriteModelScopeLegacyURL(rawURL)
	trimmed := strings.TrimRight(rewritten, "/")
	modelKind := strings.TrimSpace(stringField(params, "model_kind"))
	hfEndpoint := strings.TrimSpace(stringField(params, "hf_endpoint"))
	source, err := provisioning.ParseResolvableSourceWithEndpoint(trimmed, modelKind, hfEndpoint)
	if err != nil {
		return 0, mapModelDownloadError(err)
	}
	proxyOrigin := strings.TrimSpace(stringField(params, "proxy_origin"))
	tokenEnv := strings.TrimSpace(stringField(params, "token_env"))
	timeout := parseTimeoutSeconds(params["timeout_seconds"])
	pinnedURL, err := m.resolvePinnedModelURL(ctx, source, provisioning.ModelResolveOptions{
		URL: trimmed, Kind: source.Kind, TokenEnv: tokenEnv, Timeout: timeout,
		ProxyOrigin: proxyOrigin, HFEndpoint: hfEndpoint, Client: m.httpClient,
	})
	if err != nil {
		return 0, mapModelDownloadError(err)
	}
	resume, _ := params["resume"].(bool)
	companions, compErr := parseNodeModelCompanions(params["companions"])
	if compErr != nil {
		return 0, mapModelDownloadError(compErr)
	}
	expectedSHA := strings.ToLower(strings.TrimSpace(stringField(params, "expected_sha256")))
	acquireExpectedSHA := ""
	if len(expectedSHA) == 64 {
		if _, decErr := hex.DecodeString(expectedSHA); decErr == nil {
			acquireExpectedSHA = expectedSHA
		}
	}
	details, err := provisioning.AcquireModel(ctx, provisioning.ModelAcquireOptions{
		Source:         pinnedURL,
		OutDir:         dest,
		Kind:           source.Kind,
		TokenEnv:       tokenEnv,
		Timeout:        timeout,
		ProxyOrigin:    proxyOrigin,
		HFEndpoint:     hfEndpoint,
		Resume:         resume,
		RequirePinned:  true,
		ExpectedSHA256: acquireExpectedSHA,
		Companions:     companions,
		OnProgress:     progressCB,
		Client:         m.httpClient,
	})
	if err != nil {
		return 0, mapModelDownloadError(err)
	}
	if expectedSHA != "" {
		actualSHA := strings.ToLower(strings.TrimSpace(stringField(details, "sha256")))
		primarySHA := strings.ToLower(strings.TrimSpace(stringField(details, "primary_sha256")))
		if actualSHA != expectedSHA && primarySHA != expectedSHA {
			return 0, mapModelDownloadError(provisioning.NewPrepError("checksum_mismatch", 2, nil))
		}
	}
	return extractBytesField(details), nil
}

func parseNodeModelCompanions(raw any) ([]provisioning.ModelCompanionSpec, error) {
	if raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, provisioning.NewPrepError("invalid_model_source", 2, nil)
	}
	var specs []provisioning.ModelCompanionSpec
	if err := json.Unmarshal(encoded, &specs); err != nil {
		return nil, provisioning.NewPrepError("invalid_model_source", 2, nil)
	}
	if len(specs) == 0 {
		return nil, nil
	}
	return specs, nil
}

func (m *DownloadManager) resolvePinnedModelURL(
	ctx context.Context, source provisioning.ResolvableModelSource, opts provisioning.ModelResolveOptions,
) (string, error) {
	if isHexSHA40(source.Ref) {
		mode := "blob"
		if source.Kind == "directory" {
			mode = "tree"
		}
		suffix := ""
		if source.Path != "" {
			suffix = "/" + quoteModelPath(source.Path)
		}
		return fmt.Sprintf("https://%s/%s/%s/%s%s", source.Host(), source.Repository, mode, strings.ToLower(source.Ref), suffix), nil
	}
	resolved, err := provisioning.ResolveModelURL(ctx, opts)
	if err != nil {
		return "", err
	}
	pinnedURL, _ := resolved["pinned_url"].(string)
	if pinnedURL == "" {
		return "", provisioning.NewPrepError(
			"model_resolve_failed", 2, provisioning.FailureDetails("resolve", "upstream_http_error"),
		)
	}
	return pinnedURL, nil
}

func (m *DownloadManager) runManagedVenvDownload(
	ctx context.Context, dest string, params map[string]any, progressCB provisioning.ProgressCallback,
) (int64, map[string]any) {
	upgrade, _ := params["upgrade"].(bool)
	_, err := provisioning.PrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
		OutDir:      dest,
		Family:      strings.TrimSpace(stringField(params, "family")),
		Packages:    stringSliceParam(params, "packages"),
		WheelURLs:   stringSliceParam(params, "wheel_urls"),
		Python:      strings.TrimSpace(stringField(params, "python")),
		Version:     stringField(params, "version"),
		ReleaseID:   stringField(params, "release_id"),
		BuildID:     stringField(params, "build_id"),
		SourceURL:   stringField(params, "source_url"),
		ProxyOrigin: strings.TrimSpace(stringField(params, "proxy_origin")),
		Upgrade:     upgrade,
		UVPath:      m.uvPath,
		UVTimeout:   parseTimeoutSeconds(params["timeout_seconds"]),
		Emitter:     provisioning.NewProgressEmitter(nil, progressCB),
	})
	if err != nil {
		return 0, mapManagedVenvError(err)
	}
	return 0, nil
}

func (m *DownloadManager) runBinaryEngineDownload(
	ctx context.Context, dest string, params map[string]any, progressCB provisioning.ProgressCallback,
) (int64, map[string]any) {
	source := strings.TrimSpace(stringField(params, "source_url"))
	if source == "" {
		source = strings.TrimSpace(stringField(params, "source"))
	}
	if source == "" {
		return 0, map[string]any{"code": "download_failed", "message": "engine source URL is required"}
	}
	runtimeSpecs, err := provisioning.NormalizeRuntimeSpecs(params)
	if err != nil {
		return 0, mapBinaryEngineError(err)
	}
	resume, _ := params["resume"].(bool)
	details, err := provisioning.PrepareEngine(ctx, provisioning.EnginePrepareOptions{
		Source:         source,
		OutDir:         dest,
		ExpectedSHA256: strings.TrimSpace(stringField(params, "expected_sha256")),
		Profile:        strings.TrimSpace(stringField(params, "runtime_profile")),
		RuntimeSources: runtimeSpecs,
		ProxyOrigin:    strings.TrimSpace(stringField(params, "proxy_origin")),
		Resume:         resume,
		Timeout:        parseTimeoutSeconds(params["timeout_seconds"]),
		Emitter:        provisioning.NewProgressEmitter(nil, progressCB),
		Client:         m.httpClient,
	})
	if err != nil {
		return 0, mapBinaryEngineError(err)
	}
	return extractBytesField(details), nil
}

func extractSafeFailureDetails(details map[string]any) map[string]any {
	if len(details) == 0 {
		return nil
	}
	safe := make(map[string]any, 2)
	for _, key := range []string{"failure_stage", "failure_cause"} {
		if val, ok := details[key].(string); ok && val != "" {
			safe[key] = val
		}
	}
	if len(safe) == 0 {
		return nil
	}
	return safe
}

func mapModelDownloadError(err error) map[string]any {
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		reason := prep.Reason
		if reason == "" {
			reason = "download_failed"
		}
		payload := map[string]any{"code": reason, "message": reason}
		if safe := extractSafeFailureDetails(prep.Details); len(safe) > 0 {
			payload["details"] = safe
		}
		return payload
	}
	if contractErr, ok := errors.AsType[*evidence.ContractError](err); ok {
		return map[string]any{"code": "invalid_params", "message": contractErr.Error()}
	}
	if errors.Is(err, context.Canceled) {
		return map[string]any{"code": "cancelled", "message": "cancelled"}
	}
	return map[string]any{"code": "download_failed", "message": err.Error()}
}

func mapManagedVenvError(err error) map[string]any {
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		cause := strings.TrimSpace(stringField(prep.Details, "failure_cause"))
		msg := cause
		if msg == "" {
			msg = prep.Reason
		}
		code := prep.Reason
		if code == "invalid_input" || code == "invalid_proxy_origin" {
			code = "download_failed"
		}
		if code == "" {
			code = "engine_install_failed"
		}
		payload := map[string]any{"code": code, "message": msg}
		if safe := extractSafeFailureDetails(prep.Details); len(safe) > 0 {
			payload["details"] = safe
		}
		return payload
	}
	if contractErr, ok := errors.AsType[*evidence.ContractError](err); ok {
		return map[string]any{"code": "invalid_params", "message": contractErr.Error()}
	}
	if errors.Is(err, context.Canceled) {
		return map[string]any{"code": "cancelled", "message": "cancelled"}
	}
	return map[string]any{"code": "download_failed", "message": err.Error()}
}

func mapBinaryEngineError(err error) map[string]any {
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		reason := prep.Reason
		if reason == "" {
			reason = "engine_install_failed"
		}
		code := "engine_install_failed"
		if cause := strings.TrimSpace(stringField(prep.Details, "failure_cause")); cause != "" {
			code = cause
		}
		payload := map[string]any{"code": code, "message": reason}
		if safe := extractSafeFailureDetails(prep.Details); len(safe) > 0 {
			payload["details"] = safe
		}
		return payload
	}
	if contractErr, ok := errors.AsType[*evidence.ContractError](err); ok {
		return map[string]any{"code": "invalid_params", "message": contractErr.Error()}
	}
	if errors.Is(err, context.Canceled) {
		return map[string]any{"code": "cancelled", "message": "cancelled"}
	}
	return map[string]any{"code": "download_failed", "message": err.Error()}
}

func isHexSHA40(ref string) bool {
	if len(ref) != 40 {
		return false
	}
	_, err := hex.DecodeString(ref)
	return err == nil
}

func isUnreservedURLByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
		b == '-' || b == '.' || b == '_' || b == '~'
}

func quoteModelPath(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreservedURLByte(c) || c == '/' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}

func parseTimeoutSeconds(raw any) time.Duration {
	var sec float64
	switch v := raw.(type) {
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0
		}
		sec = f
	case float64:
		sec = v
	case int:
		sec = float64(v)
	case int64:
		sec = float64(v)
	default:
		return 0
	}
	if math.IsNaN(sec) || math.IsInf(sec, 0) || sec == 0 {
		return 0
	}
	return time.Duration(sec * float64(time.Second))
}

func extractBytesField(details map[string]any) int64 {
	if details == nil {
		return 0
	}
	switch v := details["bytes"].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return int64(v)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n
		}
	}
	return 0
}

func stringSliceParam(params map[string]any, key string) []string {
	raw, exists := params[key]
	if !exists || raw == nil {
		return nil
	}
	if list, ok := raw.([]string); ok {
		return append([]string(nil), list...)
	}
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, okStr := item.(string); okStr && s != "" {
			out = append(out, s)
		}
	}
	return out
}
