package evidence

import (
	"maps"
	"math"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
)

var (
	windowsAbsDriveRe = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	llamaBuildRe      = regexp.MustCompile(`^b[0-9]{1,12}-(?:[a-fA-F0-9]{7,40}|unknown)$`)
	semverRe          = regexp.MustCompile(`^[0-9][A-Za-z0-9.+_-]{0,127}$`)
	omlxVerRe         = regexp.MustCompile(`^v?[0-9][A-Za-z0-9.+_-]{0,127}$`)
	strataVerRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_/\- ]{0,127}$`)
	promPrefixRe      = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*`)
	promSampleRe      = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(.*)\})?[ \t]+(\S+)(?:[ \t]+(\S+))?$`)
	promLabelRe       = regexp.MustCompile(`^\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*=\s*"((?:[^"\\\n]|\\[\\"n])*)"\s*`)
	prefixRequiredMetrics = map[string][]string{
		"llamacpp:":   {"llamacpp:requests_processing", "llamacpp:requests_deferred"},
		"engine_fit:": {"engine_fit:num_requests_running", "engine_fit:num_requests_waiting", "engine_fit:poisoned"},
		"vllm:":       {"vllm:num_requests_running", "vllm:num_requests_waiting"},
		"splash_":     {"splash_frontend_active", "splash_frontend_waiting", "splash_scheduler_queued", "splash_scheduler_prefilling", "splash_scheduler_decoding"},
	}
	prefixOptionalMetrics = map[string][]string{"vllm:": {"vllm:num_requests_swapped"}}
	localBindKeys         = []string{"schema_version", "definition", "installation_sha256", "service"}
	localSvcKeys         = []string{"pid", "start_ticks", "origin", "address", "port", "executable_sha256", "argv_sha256", "cwd_sha256", "listener_inode", "listener_identity", "listener_source", "model_binding", "workers"}
	localWorkerKeys      = []string{"pid", "parent_pid", "start_ticks", "executable_sha256", "argv_sha256", "cwd_sha256"}
	localSnapKeys        = []string{"definition", "family", "served_model", "binding", "source", "raw_metrics", "observation", "client_uncertain", "missing_reason"}
)

func sameAbsolutePath(a, b string) bool {
	norm := func(raw string) (string, bool) {
		if strings.HasPrefix(raw, "/") {
			c := path.Clean(raw)
			return "u:" + c, c == raw && !strings.Contains("/"+raw+"/", "/../")
		}
		if windowsAbsDriveRe.MatchString(raw) {
			n := strings.ReplaceAll(raw, "/", `\`)
			return "w:" + strings.ToLower(n[:2]+strOrDefault(strings.TrimRight(n[2:], `\`), `\`)), !slices.Contains(strings.Split(n[2:], `\`), "..")
		}
		return "", false
	}
	na, okA := norm(a)
	nb, okB := norm(b)
	return okA && okB && na == nb
}

func validProcHashes(m map[string]any) (int64, int64, bool) {
	pid, pOk := asPosInt(m["pid"])
	ticks, tOk := asPosInt(m["start_ticks"])
	return pid, ticks, pOk && tOk && isHex(m["executable_sha256"], 64) && isHex(m["argv_sha256"], 64) && isHex(m["cwd_sha256"], 64)
}

func ValidateLocalBinding(binding, config map[string]any) (map[string]any, error) {
	fail := &PreflightError{Code: "local_engine_binding_invalid"}
	sv, svOk := asInt64(binding["schema_version"])
	svc := mapAt(binding, "service")
	pid, ticks, pOk := validProcHashes(svc)
	port, portOk := asPosInt(svc["port"])
	src, modelBind := strAt(svc, "listener_source"), mapAt(svc, "model_binding")
	workers, wOk := asSlice(svc["workers"])
	eng, ep, modelCfg := mapAt(config, "engine"), mapAt(config, "endpoint"), mapAt(config, "model")
	origin := strAt(ep, "url")
	parsed, pErr := url.Parse(origin)
	if !hasExactKeys(binding, localBindKeys) || !svOk || sv != SchemaVersion || binding["definition"] != "local-engine-binding.v1" ||
		!isHex(binding["installation_sha256"], 64) || !hasExactKeys(svc, localSvcKeys) ||
		!pOk || !portOk || port > 65535 || !isLabel(svc["origin"]) || !isLabel(svc["address"]) || svc["listener_inode"] != nil ||
		!isLabel(svc["listener_identity"]) || (src != "lsof:TCP:LISTEN:pid" && src != "psutil:TCP:LISTEN:pid") || modelBind == nil || !wOk || pErr != nil {
		return nil, fail
	}
	addr := map[bool]string{false: parsed.Hostname(), true: strAt(svc, "address")}[parsed.Hostname() == "localhost"]
	expPort := map[bool]int64{false: 80, true: 443}[parsed.Scheme == "https"]
	if n, err := strconv.ParseInt(parsed.Port(), 10, 64); err == nil {
		expPort = n
	}
	epPID, _ := asInt64(ep["server_pid"])
	epTicks, _ := asInt64(ep["process_start_ticks"])
	if ip, err := netip.ParseAddr(addr); err != nil || !ip.IsLoopback() ||
		binding["installation_sha256"] != eng["installation_sha256"] || pid != epPID || ticks != epTicks ||
		svc["origin"] != origin || svc["address"] != addr || port != expPort ||
		modelBind["engine"] != eng["family"] || modelBind["path"] != modelCfg["local_path"] {
		return nil, fail
	}
	parents, prevPID := make(map[int64]int64, len(workers)), int64(0)
	for _, raw := range workers {
		w, ok := asMap(raw)
		wpid, _, hOk := validProcHashes(w)
		ppid, ppOk := asPosInt(w["parent_pid"])
		if !ok || !hasExactKeys(w, localWorkerKeys) || !hOk || !ppOk || wpid == pid || wpid <= prevPID {
			return nil, fail
		}
		prevPID, parents[wpid] = wpid, ppid
	}
	for wpid := range parents {
		for cur, seen := wpid, map[int64]bool{}; cur != pid; {
			parent, ok := parents[cur]
			if seen[cur] || !ok {
				return nil, fail
			}
			seen[cur], cur = true, parent
		}
	}
	return svc, nil
}

func parseEndpointJSON(eps map[string]any, key string) (map[string]any, error) {
	if m, ok := parseStrictJSONObject([]byte(strAt(mapAt(eps, key), "body"))); ok {
		if _, hasErr := m["error"]; !hasErr {
			return m, nil
		}
	}
	return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
}

func localVersionPath(family string) string {
	if proto, ok := engine.ProtocolOf(family); ok {
		return proto.VersionPath
	}
	return ""
}

func localMetricsForFamily(family string) ([]string, []string, bool) {
	proto, ok := engine.ProtocolOf(family)
	if !ok {
		return nil, nil, false
	}
	if len(proto.Queue.RequiredMetrics) > 0 {
		return proto.Queue.RequiredMetrics, proto.Queue.OptionalMetrics, true
	}
	for _, prefix := range proto.Queue.MetricPrefixes {
		if req, found := prefixRequiredMetrics[prefix]; found {
			return req, prefixOptionalMetrics[prefix], true
		}
	}
	return nil, nil, false
}

func resolveStatusServiceVersion(payload, config map[string]any) string {
	for _, cand := range []any{
		payload["version"],
		mapAt(mapAt(payload, "config"), "engine")["version"],
		mapAt(config, "engine")["version"],
	} {
		if s, ok := cand.(string); ok {
			trimmed := strings.TrimSpace(s)
			if trimmed != "" && (omlxVerRe.MatchString(trimmed) || strataVerRe.MatchString(trimmed)) {
				return trimmed
			}
		}
	}
	if sv, exists := payload["schema_version"]; exists && sv != nil {
		if n, ok := asPosInt(sv); ok {
			return "status-v" + strconv.FormatInt(n, 10)
		}
		if s := strings.TrimPrefix(strings.TrimSpace(strAt(payload, "schema_version")), "v"); s != "" && strataVerRe.MatchString(s) {
			return "status-v" + s
		}
	}
	return ""
}

func checkLoadedGaugeMetric(text, gaugeName string) (present, loaded, valid bool) {
	valid, loaded = true, true
	if gaugeName == "" {
		return false, true, true
	}
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || line[0] == '#' {
			continue
		}
		m := promSampleRe.FindStringSubmatch(line)
		if m == nil || m[1] != gaugeName {
			continue
		}
		v, err := strconv.ParseFloat(m[3], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return true, false, false
		}
		present = true
		if v != 1.0 {
			loaded = false
		}
	}
	return present, loaded, valid
}

func ParseLocalService(family string, payload, config, health map[string]any, expectedPID *int64) (map[string]any, error) {
	served := strAt(mapAt(config, "engine"), "served_model")
	expectedCtx, _ := asInt64(mapAt(config, "conditions")["context_size"])
	inv := NewEvidenceError("local_engine_queue_evidence_invalid")
	proto, _ := engine.ProtocolOf(family)
	caps, _ := engine.CapabilitiesOf(family)
	mk := func(eng, ver string) map[string]any {
		return map[string]any{"engine": eng, "version": ver, "served_model": served, "version_source": proto.VersionPath}
	}
	switch {
	case caps.RequiresRuntimeConfig:
		expectedSvc := proto.Health.RequireJSONFields["service"]
		hc, hcOk := asInt64(health["max_context"])
		if health["service"] != expectedSvc || health["loaded"] != true || (health["model"] != nil && health["model"] != served) ||
			(health["max_context"] != nil && (!hcOk || hc != expectedCtx)) ||
			payload["service"] != expectedSvc || payload["model"] != served || (payload["loaded"] != nil && payload["loaded"] != true) {
			return nil, inv
		}
		ctxMap, reportedCtx := mapAt(payload, "context"), int64(0)
		for _, c := range []any{payload["max_context"], payload["cache_max_tokens"], ctxMap["max_positions"], ctxMap["native"]} {
			if n, ok := asPosInt(c); ok {
				reportedCtx = n
				break
			}
		}
		if ver := strings.TrimSpace(strAt(payload, "engine")); reportedCtx == expectedCtx && strataVerRe.MatchString(ver) {
			out := mk(family, ver)
			out["max_context"] = reportedCtx
			return out, nil
		}
	case proto.Queue.UsesJSONStatus:
		ver := strings.TrimSpace(strAt(payload, "version"))
		pid, pidOk := asInt64(health["pid"])
		if health["status"] == "healthy" && payload["status"] == "ok" && omlxVerRe.MatchString(ver) && (expectedPID == nil || (pidOk && pid == *expectedPID)) {
			return mk(family, ver), nil
		}
	case proto.VersionPath == "/props":
		if ver := strAt(payload, "build_info"); llamaBuildRe.MatchString(ver) {
			return mk(family, ver), nil
		}
	case proto.VersionPath == "/status":
		if payload["ready"] != true {
			return nil, inv
		}
		if expectedPID != nil {
			inst := mapAt(payload, "instance")
			if pid, ok := asInt64(inst["pid"]); !ok || pid != *expectedPID {
				return nil, inv
			}
		}
		var reportedCtx int64
		if capsMap := mapAt(payload, "capabilities"); len(capsMap) > 0 {
			if rawCtx, exists := capsMap["max_context_tokens"]; exists && rawCtx != nil {
				n, ok := asPosInt(rawCtx)
				if !ok || (expectedCtx > 0 && n != expectedCtx) {
					return nil, inv
				}
				reportedCtx = n
			}
		}
		if ver := resolveStatusServiceVersion(payload, config); ver != "" {
			out := mk(family, ver)
			if reportedCtx > 0 {
				out["max_context"] = reportedCtx
			}
			return out, nil
		}
	default:
		ml, mlOk := asInt64(payload["max_model_len"])
		if caps.SupportsFormalMode && (payload["local_engine_protocol"] != "mlx-lm-formal.v1" || payload["synthetic"] != false || !mlOk || ml != expectedCtx) {
			return nil, inv
		}
		if ver := strAt(payload, "version"); semverRe.MatchString(ver) {
			return mk(family, ver), nil
		}
	}
	return nil, inv
}

func ParseLocalIdleMetrics(engineName, text string) (map[string]any, error) {
	inv := NewEvidenceError("local_engine_queue_evidence_invalid")
	req, opt, ok := localMetricsForFamily(engineName)
	if !ok {
		return nil, inv
	}
	if proto, hasProto := engine.ProtocolOf(engineName); hasProto && proto.Queue.LoadedGaugeName != "" {
		present, loaded, valid := checkLoadedGaugeMetric(text, proto.Queue.LoadedGaugeName)
		if !valid || (present && !loaded) {
			return nil, inv
		}
	}
	relevant := append(append([]string(nil), req...), opt...)
	byMetric := make(map[string]map[string]map[string]any, len(relevant))
	for _, n := range relevant {
		byMetric[n] = map[string]map[string]any{}
	}
	esc := strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, "\n")
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || line[0] == '#' || !slices.Contains(relevant, promPrefixRe.FindString(line)) {
			continue
		}
		m := promSampleRe.FindStringSubmatch(line)
		if m == nil {
			return nil, inv
		}
		lbls := map[string]any{}
		for rem := m[2]; strings.TrimSpace(rem) != ""; {
			lm := promLabelRe.FindStringSubmatchIndex(rem)
			if lm == nil || lbls[rem[lm[2]:lm[3]]] != nil {
				return nil, inv
			}
			lbls[rem[lm[2]:lm[3]]], rem = esc.Replace(rem[lm[4]:lm[5]]), rem[lm[1]:]
			if rem != "" && rem[0] != ',' {
				return nil, inv
			}
			rem = strings.TrimPrefix(rem, ",")
		}
		var sb strings.Builder
		for _, k := range slices.Sorted(maps.Keys(lbls)) {
			sb.WriteString(k + "\x00" + lbls[k].(string) + "\x01")
		}
		lKey := sb.String()
		val, vErr := strconv.ParseFloat(m[3], 64)
		ts, tsErr := strconv.ParseFloat(m[4], 64)
		if byMetric[m[1]][lKey] != nil || vErr != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || math.Trunc(val) != val ||
			(m[4] != "" && (tsErr != nil || math.IsNaN(ts) || math.IsInf(ts, 0))) {
			return nil, inv
		}
		byMetric[m[1]][lKey] = map[string]any{"metric": m[1], "labels": lbls, "value": val}
	}
	firstKeys := slices.Sorted(maps.Keys(byMetric[req[0]]))
	if len(firstKeys) == 0 || slices.ContainsFunc(req[1:], func(n string) bool { return !slices.Equal(slices.Sorted(maps.Keys(byMetric[n])), firstKeys) }) {
		return nil, inv
	}
	var rows []any
	allZero := true
	for _, name := range slices.Sorted(maps.Keys(byMetric)) {
		for _, lKey := range slices.Sorted(maps.Keys(byMetric[name])) {
			row := byMetric[name][lKey]
			allZero, rows = allZero && row["value"].(float64) == 0, append(rows, row)
		}
	}
	return map[string]any{"idle": allZero, "source": "/metrics", "values": rows}, nil
}

func VerifyLocalQueue(family, _ string, rawMetrics *string, observation map[string]any) (map[string]any, error) {
	inv := NewEvidenceError("local_engine_queue_evidence_invalid")
	proto, _ := engine.ProtocolOf(family)
	caps, _ := engine.CapabilitiesOf(family)
	switch {
	case proto.Queue.UsesJSONStatus:
		a, aOk := asNonNegInt(observation["active_requests"])
		w, wOk := asNonNegInt(observation["waiting_requests"])
		l, lOk := asNonNegInt(observation["models_loading"])
		if rawMetrics != nil || observation["status"] != "ok" || !aOk || !wOk || !lOk {
			return nil, inv
		}
		return map[string]any{"idle": a == 0 && w == 0 && l == 0, "active_requests": a, "waiting_requests": w, "models_loading": l}, nil
	case rawMetrics != nil:
		return ParseLocalIdleMetrics(family, *rawMetrics)
	case caps.RequiresRuntimeConfig:
		busy, bOk := observation["busy"].(bool)
		queued, qOk := asNonNegInt(observation["queued"])
		if !bOk || !qOk || (observation["loaded"] != nil && observation["loaded"] != true) {
			return nil, inv
		}
		return map[string]any{"idle": !busy && queued == 0, "busy": busy, "queued": queued}, nil
	case proto.Queue.StatusFallback == "/status" && observation != nil:
		if observation["ready"] != true {
			return nil, inv
		}
		frontend, scheduler := mapAt(observation, "frontend"), mapAt(observation, "scheduler")
		a, aOk := asNonNegInt(frontend["active"])
		w, wOk := asNonNegInt(frontend["waiting"])
		q, qOk := asNonNegInt(scheduler["queued"])
		p, pOk := asNonNegInt(scheduler["prefilling"])
		d, dOk := asNonNegInt(scheduler["decoding"])
		if !aOk || !wOk || !qOk || !pOk || !dOk {
			return nil, inv
		}
		return map[string]any{
			"idle":                 a == 0 && w == 0 && q == 0 && p == 0 && d == 0,
			"frontend_active":      a,
			"frontend_waiting":     w,
			"scheduler_queued":     q,
			"scheduler_prefilling": p,
			"scheduler_decoding":   d,
		}, nil
	default:
		return nil, inv
	}
}

func verifyLocalBoundService(trial *TrialEvidence, config map[string]any) (map[string]any, error) {
	inv := NewEvidenceError("local_engine_queue_evidence_invalid")
	identity, err := trial.Observation("identity", "", "")
	localID := mapAt(identity, "local_engine")
	rtMap, binding := mapAt(localID, "runtime"), mapAt(localID, "binding")
	svc, bErr := ValidateLocalBinding(binding, config)
	eng, epCfg := mapAt(config, "engine"), mapAt(config, "endpoint")
	family, served, inst := strAt(eng, "family"), strAt(eng, "served_model"), mapAt(rtMap, "installation")
	caps, _ := engine.CapabilitiesOf(family)
	proto, _ := engine.ProtocolOf(family)
	startupArgs, argsOk := stringSliceField(eng, "startup_args")
	argvBytes := []byte(strings.Join(append([]string{strAt(inst, "executable")}, startupArgs...), "\x00") + "\x00")
	rtRaw, e1 := canonicaljson.MarshalCompact(rtMap)
	bRaw, e2 := canonicaljson.MarshalCompact(binding)
	if firstErr(err, bErr, e1, e2) != nil || rtMap == nil || binding == nil || !argsOk || inst["family"] != family ||
		SHA256Bytes(rtRaw) != eng["installation_sha256"] || SHA256Bytes(bRaw) != epCfg["binding_sha256"] ||
		svc["argv_sha256"] != SHA256Bytes(argvBytes) || svc["cwd_sha256"] != SHA256Bytes([]byte(strAt(eng, "working_directory"))) ||
		(caps.SupportsFormalMode && ValidateFormalMLXStartupFlags(startupArgs) != nil) {
		return nil, inv
	}
	capObs, err := trial.Observation("engine_capabilities", "", "")
	if err != nil || capObs == nil {
		return nil, inv
	}
	if capObs["definition"] != LocalObservationDefinition || capObs["family"] != family || capObs["mode"] != "native" {
		return nil, NewEvidenceError("local_engine_capability_binding_mismatch")
	}
	eps := mapAt(capObs, "endpoints")
	payload, err := parseEndpointJSON(eps, localVersionPath(family))
	var health map[string]any
	if err == nil && (caps.RequiresRuntimeConfig || proto.Queue.UsesJSONStatus) {
		health, err = parseEndpointJSON(eps, "/health")
	}
	if err != nil {
		return nil, err
	}
	var expPID *int64
	if proto.Queue.UsesJSONStatus || proto.VersionPath == "/status" {
		pid, _ := asInt64(svc["pid"])
		expPID = &pid
	}
	if proto.Queue.UsesJSONStatus {
		body, err := parseEndpointJSON(eps, "/v1/models/status")
		entries, ok := asSlice(body["models"])
		if err != nil || !ok || len(entries) != 1 {
			return nil, firstErr(err, inv)
		}
		if e, ok := asMap(entries[0]); !ok || e["id"] != served || !sameAbsolutePath(strAt(e, "model_path"), strAt(mapAt(config, "model"), "local_path")) {
			return nil, inv
		}
	}
	verified, err := ParseLocalService(family, payload, config, health, expPID)
	if err != nil {
		return nil, err
	}
	if props, err := trial.Observation("service_properties", "", ""); err != nil || !ValuesEqual(props, map[string]any{"service": verified, "observation": capObs}) {
		return nil, NewEvidenceError("local_engine_service_evidence_mismatch")
	}
	return svc, nil
}

func verifyLocalSnapshot(data, config, binding map[string]any) (bool, bool, error) {
	if data["scope"] != "native_endpoints" || data["missing_reason"] != "native_lifecycle_unavailable" {
		return false, false, NewEvidenceError("native_evidence_cannot_prove_engine_drain")
	}
	signals, eng := mapAt(data, "signals"), mapAt(config, "engine")
	snap, family := mapAt(signals, "queue_snapshot"), strAt(eng, "family")
	uncertain, uOk := snap["client_uncertain"].(bool)
	if !hasExactKeys(snap, localSnapKeys) || snap["definition"] != "local-engine-queue.v1" || snap["family"] != family ||
		snap["served_model"] != eng["served_model"] || !ValuesEqual(snap["binding"], binding) || !uOk {
		return false, false, NewEvidenceError("local_engine_queue_binding_mismatch")
	}
	if obsMap := mapAt(snap, "observation"); obsMap == nil {
		if snap["observation"] != nil || snap["missing_reason"] != "local_engine_queue_unverified" || !uncertain {
			return false, false, NewEvidenceError("local_engine_queue_missing_reason")
		}
		return false, true, nil
	} else if snap["missing_reason"] != nil {
		return false, false, NewEvidenceError("local_engine_queue_missing_reason")
	} else {
		src := strAt(snap, "source")
		ep := mapAt(signals, src)
		if sc, ok := asInt64(ep["status_code"]); ep["available"] != true || !ok || sc != 200 || ep["missing_reason"] != nil {
			return false, false, NewEvidenceError("local_engine_queue_source_mismatch")
		}
		var parsed map[string]any
		var err error
		if rm, ok := snap["raw_metrics"].(string); snap["raw_metrics"] != nil {
			if !ok || ep["body"] != rm {
				return false, false, NewEvidenceError("local_engine_queue_source_mismatch")
			}
			parsed, err = VerifyLocalQueue(family, strAt(eng, "served_model"), &rm, obsMap)
		} else if stObj, pErr := parseEndpointJSON(signals, src); pErr != nil {
			err = pErr
		} else {
			parsed, err = VerifyLocalQueue(family, strAt(eng, "served_model"), nil, stObj)
		}
		if err != nil {
			return false, false, err
		}
		if !ValuesEqual(parsed, obsMap) {
			return false, false, NewEvidenceError("local_engine_queue_reconstruction_mismatch")
		}
		return parsed["idle"] == true && !uncertain, uncertain, nil
	}
}

func VerifyLocalQueueEvents(trial *TrialEvidence, config map[string]any, events []map[string]any) (bool, error) {
	if mapAt(config, "engine")["adapter"] != LocalAdapter {
		return false, NewEvidenceError("local_engine_profile_required")
	}
	binding, err := verifyLocalBoundService(trial, config)
	if err != nil {
		return false, err
	}
	receiptKeys, err := trial.observationKeys("native_clean_receipt", "client_complete")
	if err != nil {
		return false, err
	}
	receipts, completed, postReady := make(map[string]bool, len(receiptKeys)), map[string]bool{}, map[string]bool{}
	for _, k := range receiptKeys {
		receipts[k] = true
	}
	var ready, poisoned, finished bool
	var active, last string
	for _, ev := range events {
		key, data := strAt(ev, "request_id"), mapAt(ev, "data")
		switch ev["event_type"] {
		case "native_observed":
			obsReady, uncertain, err := verifyLocalSnapshot(data, config, binding)
			if err != nil {
				return false, err
			}
			if (poisoned || active != "") && !uncertain {
				return false, NewEvidenceError("local_engine_uncertainty_erased")
			}
			poisoned = poisoned || uncertain
			if ev["request_id"] == nil {
				ready = obsReady
			} else if key != last || active != "" {
				return false, NewEvidenceError("local_engine_queue_request_mismatch")
			} else if obsReady {
				if !completed[key] {
					return false, NewEvidenceError("local_engine_failed_request_cleaned")
				}
				postReady[key], ready = true, true
			}
		case "request_started":
			if !ready || poisoned || active != "" {
				return false, NewEvidenceError("local_engine_request_without_queue_admission")
			}
			if last != "" && (!postReady[last] || !receipts[last]) {
				return false, NewEvidenceError("local_engine_request_before_clean_receipt")
			}
			ready, active = false, key
		case "request_finished":
			if active != key {
				return false, NewEvidenceError("local_engine_queue_request_mismatch")
			}
			active, last = "", key
			completed[key], poisoned = data["execution_state"] == "completed", poisoned || data["execution_state"] != "completed"
		case "idle_observed", "lab_wire":
			return false, NewEvidenceError("native_evidence_cannot_prove_engine_drain")
		case "run_stopped":
			finished = finished || data["reason"] == "plan_finished"
		}
	}
	if !maps.Equal(receipts, postReady) || (finished && (active != "" || !maps.Equal(completed, postReady))) {
		return false, NewEvidenceError("local_engine_queue_receipt_mismatch")
	}
	return false, nil
}
