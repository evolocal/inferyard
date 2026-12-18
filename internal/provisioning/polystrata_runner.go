package provisioning

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	psMaxLogBytes      = 16 * 1024 * 1024
	psTruncatedNotice  = "[log truncated at 16 MiB]\n"
	psTruncNoticeBytes = len(psTruncatedNotice)
)

type psSetupRequest struct {
	root, venvPy, dataDir, logPath, mode, system string
	family, model, backend, modelSource, gguf    string
	contextSize                                  *int
	proxyOrigin                                  string
	env                                          map[string]string
	timeout                                      time.Duration
	emitter                                      *ProgressEmitter
}

type psLogWriter struct {
	f         *os.File
	written   int
	truncated bool
}

func (w *psLogWriter) write(text string) string {
	cleaned := SanitizePolystrataLogLine(text)
	if cleaned == "" {
		return ""
	}
	size := len(cleaned) + 1
	if w.written+size+psTruncNoticeBytes <= psMaxLogBytes {
		_, _ = w.f.WriteString(cleaned + "\n")
		w.written += size
	} else if !w.truncated {
		_, _ = w.f.WriteString(psTruncatedNotice)
		w.written += psTruncNoticeBytes
		w.truncated = true
	}
	return cleaned
}

func psSetupErr(reason, stage, cause, logPath string, code int, extra map[string]any) *PreparationError {
	d := FailureDetails(stage, cause)
	for k, v := range extra {
		d[k] = v
	}
	if logPath != "" {
		d["log_path"] = logPath
	}
	return NewPrepError(reason, code, d)
}

func psLookupEnvValue(envMap map[string]string, target string) string {
	if v, ok := envMap[target]; ok {
		return v
	}
	for k, v := range envMap {
		if strings.EqualFold(k, target) {
			return v
		}
	}
	return ""
}

func psSetDefaultEnv(envMap map[string]string, target, value string) {
	if strings.TrimSpace(psLookupEnvValue(envMap, target)) != "" {
		return
	}
	for k := range envMap {
		if strings.EqualFold(k, target) && k != target {
			delete(envMap, k)
		}
	}
	envMap[target] = value
}

func psReplaceNoProxyEnv(env []string, value string) []string {
	filtered := make([]string, 0, len(env)+2)
	for _, entry := range env {
		if k, _, ok := strings.Cut(entry, "="); ok && strings.EqualFold(k, "no_proxy") {
			continue
		}
		filtered = append(filtered, entry)
	}
	return append(filtered, "NO_PROXY="+value, "no_proxy="+value)
}

func psPrepareSetupEnv(root, modelSource, proxyOrigin, mode string, overrideEnv map[string]string) ([]string, error) {
	cfgDir := filepath.Join(root, ConfigDirName)
	if psExistsLstat(cfgDir) && (psIsLinkedPath(cfgDir) || !psIsDirPath(cfgDir)) {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		return nil, diskErr(err)
	}
	var envMap map[string]string
	if overrideEnv != nil {
		envMap = make(map[string]string, len(overrideEnv)+6)
		for k, v := range overrideEnv {
			envMap[k] = v
		}
	} else {
		envMap = psEnvMap(nil)
	}
	envMap["PYTHONUNBUFFERED"], envMap["PYTHONUTF8"] = "1", "1"
	psSetConfigEnv(envMap, cfgDir)
	if modelSource != "" {
		envMap["STRATA_SOURCE"] = modelSource
	}
	effectiveSource := strings.ToLower(strings.TrimSpace(psLookupEnvValue(envMap, "STRATA_SOURCE")))
	isModelScopeSource := effectiveSource == "modelscope" || effectiveSource == "ms"
	hfEndpointRaw := strings.TrimSpace(psLookupEnvValue(envMap, "HF_ENDPOINT"))
	effHFEndpoint := normalizeHFEndpoint(hfEndpointRaw)
	if hfEndpointRaw != "" && IsHFMirrorHost(hfEndpointRaw) {
		ScrubHFCredentialEnv(envMap)
	}
	isHFMirror := !isModelScopeSource &&
		hfEndpointRaw != "" && !isHFOriginHost(endpointHostname(effHFEndpoint))
	if isHFMirror {
		psSetDefaultEnv(envMap, "HF_HUB_DISABLE_XET", "1")
	}
	baseEnv := make([]string, 0, len(envMap))
	for k, v := range envMap {
		baseEnv = append(baseEnv, k+"="+v)
	}
	if isHFMirror && mode == "jsonl" {
		// Force direct connections for HF mirror model downloads, bypassing explicit,
		// environment, and OS system proxies (including macOS _scproxy via NO_PROXY=*).
		return psReplaceNoProxyEnv(stripSubprocessProxyEnv(baseEnv), "*"), nil
	}
	runEnv, err := ApplySubprocessProxyEnv(baseEnv, proxyOrigin, "")
	if err != nil {
		return nil, err
	}
	if isHFMirror {
		mirrorHost := endpointHostname(effHFEndpoint)
		merged := MergeNoProxy(
			psLookupEnvValue(envMap, "NO_PROXY"),
			psLookupEnvValue(envMap, "no_proxy"),
			mirrorHost, "."+mirrorHost, HFMirrorHost, "."+HFMirrorHost,
			"hf.co", ".hf.co", "huggingface.co", ".huggingface.co",
		)
		runEnv = psReplaceNoProxyEnv(runEnv, merged)
	} else if proxyOrigin != "" && strings.EqualFold(strings.TrimSpace(modelSource), "modelscope") {
		merged := MergeNoProxy(psLookupEnvValue(envMap, "NO_PROXY"), psLookupEnvValue(envMap, "no_proxy"), "modelscope.cn", ".modelscope.cn")
		runEnv = psReplaceNoProxyEnv(runEnv, merged)
	}
	return runEnv, nil
}

func psRunSetupProcess(ctx context.Context, req psSetupRequest) (string, error) {
	cmdArgs := BuildPolystrataSetupCommand(req.root, req.venvPy, req.dataDir, req.system, req.family, req.model, req.contextSize, req.backend, req.modelSource, req.gguf)
	isJSONL := req.mode == "jsonl"
	if isJSONL && req.system != "Darwin" {
		cmdArgs = append(cmdArgs, "--output", "jsonl")
	}
	runEnv, err := psPrepareSetupEnv(req.root, req.modelSource, req.proxyOrigin, req.mode, req.env)
	if err != nil {
		return "", err
	}
	if psExistsLstat(req.logPath) && (psIsLinkedPath(req.logPath) || psIsDirPath(req.logPath)) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	stage, step, stepTotal := "setup_engine", 3, 4
	initDetail := "running PolyStrata setup.py"
	if isJSONL {
		stage, step, stepTotal = "downloading_model", 2, 3
		initDetail = fmt.Sprintf("acquiring PolyStrata model %s/%s", req.family, req.model)
	}
	curStep := &step
	req.emitter.Emit(stage, 0, nil, curStep, &stepTotal, nil, initDetail, true)

	cmd := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	cmd.Dir, cmd.Env = req.root, runEnv
	psConfigureProcGroup(cmd)
	outR, outW, err := os.Pipe()
	if err != nil {
		return "", psSetupErr("polystrata_setup_failed", stage, ClassifyOSError(err), "", 2, nil)
	}
	var errR, errW *os.File
	if isJSONL {
		if errR, errW, err = os.Pipe(); err != nil {
			_ = outR.Close()
			_ = outW.Close()
			return "", psSetupErr("polystrata_setup_failed", stage, ClassifyOSError(err), "", 2, nil)
		}
		cmd.Stdout, cmd.Stderr = outW, errW
	} else {
		cmd.Stdout, cmd.Stderr = outW, outW
	}
	closeAllPipes := func() {
		_ = outR.Close()
		_ = outW.Close()
		if errR != nil {
			_ = errR.Close()
		}
		if errW != nil {
			_ = errW.Close()
		}
	}
	if ctx.Err() != nil {
		closeAllPipes()
		return "", psSetupErr("polystrata_setup_cancelled", stage, "cancelled", req.logPath, 130, nil)
	}
	if err := cmd.Start(); err != nil {
		closeAllPipes()
		return "", psSetupErr("polystrata_setup_failed", stage, ClassifyOSError(err), "", 2, nil)
	}
	_ = outW.Close()
	if errW != nil {
		_ = errW.Close()
	}
	pgid := cmd.Process.Pid
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var closeOnce sync.Once
	closeReaders := func() {
		closeOnce.Do(func() {
			_ = outR.Close()
			if errR != nil {
				_ = errR.Close()
			}
		})
	}
	defer closeReaders()
	logFile, err := os.OpenFile(req.logPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		psTerminateProcessGroup(cmd, pgid)
		<-waitCh
		return "", diskErr(err)
	}
	defer logFile.Close()
	writer := &psLogWriter{f: logFile}
	type chunkMsg struct {
		stream string
		data   []byte
		eof    bool
	}
	ch := make(chan chunkMsg, 64)
	stopPump := make(chan struct{})
	var stopOnce sync.Once
	closeStop := func() { stopOnce.Do(func() { close(stopPump) }) }
	defer closeStop()
	openStreams := 1
	var pumpWG sync.WaitGroup
	startPump := func(name string, r io.Reader) {
		pumpWG.Add(1)
		go func() {
			defer pumpWG.Done()
			buf := make([]byte, 4096)
			for {
				n, rErr := r.Read(buf)
				if n > 0 {
					select {
					case ch <- chunkMsg{stream: name, data: append([]byte(nil), buf[:n]...)}:
					case <-stopPump:
						return
					}
				}
				if rErr != nil {
					select {
					case ch <- chunkMsg{stream: name, eof: true}:
					case <-stopPump:
					}
					return
				}
			}
		}()
	}
	startPump("out", outR)
	if errR != nil {
		openStreams++
		startPump("err", errR)
	}
	var lastErr, humanErr, lastStderr, reportedCfg string
	var lastErrMeta map[string]any
	handleLine := func(stream, raw string) {
		if !isJSONL {
			stage, curStep = ParsePolystrataSetupLine(writer.write(raw), stage, curStep, req.emitter)
			return
		}
		if stream != "out" {
			if cleaned := writer.write(raw); cleaned != "" {
				if trimmed := strings.TrimSpace(cleaned); strings.HasPrefix(trimmed, "[X]") {
					if m := strings.TrimSpace(trimmed[3:]); m != "" {
						humanErr = m
					}
				} else {
					lastStderr = cleaned
				}
			}
			return
		}
		parsed := ParsePolystrataSetupJSONLLine(raw, stage, curStep, req.emitter, 3)
		stage, curStep = parsed.Stage, parsed.Step
		if parsed.RunConfig != "" {
			reportedCfg = parsed.RunConfig
		}
		if parsed.ErrorDetail != "" {
			lastErr, lastErrMeta = SanitizePolystrataLogLine(parsed.ErrorDetail), parsed.ErrorMeta
			writer.write("[error] " + lastErr)
		} else if !parsed.Matched {
			cleaned := writer.write(raw)
			if trimmed := strings.TrimSpace(cleaned); strings.HasPrefix(trimmed, "[X]") {
				if m := strings.TrimSpace(trimmed[3:]); m != "" {
					humanErr = m
				}
			}
			stage, curStep = ParsePolystrataSetupLine(cleaned, stage, curStep, req.emitter)
		}
	}
	buffers := map[string]string{"out": "", "err": ""}
	flush := func(stream, add string, final bool) {
		buf := buffers[stream] + add
		for {
			i := strings.IndexAny(buf, "\r\n")
			if i < 0 {
				break
			}
			handleLine(stream, buf[:i])
			buf = buf[i+1:]
		}
		if final && buf != "" {
			handleLine(stream, buf)
			buf = ""
		}
		buffers[stream] = buf
	}
	timeout := req.timeout
	if timeout <= 0 {
		timeout = 3600 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for openStreams > 0 {
		select {
		case <-ctx.Done():
			closeStop()
			psTerminateProcessGroup(cmd, pgid)
			<-waitCh
			closeReaders()
			pumpWG.Wait()
			return "", psSetupErr("polystrata_setup_cancelled", stage, "cancelled", req.logPath, 130, nil)
		case <-timer.C:
			closeStop()
			psTerminateProcessGroup(cmd, pgid)
			<-waitCh
			closeReaders()
			pumpWG.Wait()
			return "", psSetupErr("polystrata_setup_timeout", stage, "timeout", req.logPath, 2, nil)
		case msg := <-ch:
			if msg.eof {
				openStreams--
				flush(msg.stream, "", true)
			} else {
				flush(msg.stream, string(msg.data), false)
			}
		}
	}
	pumpWG.Wait()
	var waitErr error
	select {
	case <-ctx.Done():
		psTerminateProcessGroup(cmd, pgid)
		<-waitCh
		return "", psSetupErr("polystrata_setup_cancelled", stage, "cancelled", req.logPath, 130, nil)
	case waitErr = <-waitCh:
	case <-time.After(5 * time.Second):
		psTerminateProcessGroup(cmd, pgid)
		<-waitCh
		return "", psSetupErr("polystrata_setup_timeout", stage, "timeout", req.logPath, 2, nil)
	}
	if waitErr != nil {
		rc := 1
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			rc = exitErr.ExitCode()
		}
		extra := map[string]any{"exit_code": rc}
		if isJSONL {
			if msg := firstNonEmpty(lastErr, firstNonEmpty(humanErr, lastStderr)); msg != "" {
				if len(msg) > 300 {
					msg = msg[:300]
				}
				extra["detail"] = msg
			}
			for k, v := range lastErrMeta {
				if s, ok := v.(string); ok {
					extra[k] = SanitizePolystrataLogLine(s)
				} else {
					extra[k] = v
				}
			}
		}
		return "", psSetupErr("polystrata_setup_failed", stage, "polystrata_setup_failed", req.logPath, 2, extra)
	}
	return reportedCfg, nil
}
