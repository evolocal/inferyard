package agentbench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"inferyard/internal/dimahome"
	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
)

const dimaBaseOverheadBytes = 65040

var dimaSessionLineRe = regexp.MustCompile(`(?i)\bsession\s*:\s*([A-Za-z0-9_-]{8,128})`)

type dimaDriver struct{}

func (dimaDriver) ID() string             { return "dima" }
func (dimaDriver) DisplayName() string    { return "Dima" }
func (dimaDriver) BaseOverheadBytes() int { return dimaBaseOverheadBytes }

func (dimaDriver) DefaultProtocolMode(opts map[string]string) proxy.ProtocolMode {
	if strings.EqualFold(strings.TrimSpace(opts["provider_kind"]), "openai-responses") {
		return proxy.ProtocolModeNativeResponses
	}
	return proxy.ProtocolModeNativeChat
}

func (d dimaDriver) Detect(ctx context.Context, binaryOverride string) DriverInfo {
	info := DriverInfo{
		ID:                d.ID(),
		DisplayName:       d.DisplayName(),
		BaseOverheadBytes: d.BaseOverheadBytes(),
	}
	binPath, err := resolveBinary("dima", binaryOverride)
	if err != nil {
		info.DetectError = err.Error()
		return info
	}
	info.Available = true
	info.BinaryPath = binPath
	info.BinarySHA256 = hashBinaryResolved(binPath)
	info.Version = probeBinaryVersion(ctx, binPath, "--version")
	return info
}

func (d dimaDriver) Run(ctx context.Context, req DriverRunRequest) (outcome DriverRunOutcome, retErr error) {
	binPath, err := resolveBinary("dima", req.BinaryPath)
	if err != nil {
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("locate dima binary: %w", err)
	}

	home, err := dimahome.Open("iy-d-")
	if err != nil {
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("create short dima home: %w", err)
	}
	shortHome := home.Dir

	extraEnv := dimaProcessEnvMap(shortHome, req.ProxyAuthToken, req.TestRunnerBin)
	env := sanitizedEnv(
		[]string{"OPENAI_", "ANTHROPIC_", "GEMINI_", "DIM_"},
		extraEnv,
	)

	defer func() {
		if closeErr := home.Close(binPath, env); closeErr != nil && retErr == nil {
			retErr = closeErr
		}
	}()

	providerKind := strings.TrimSpace(req.DriverOptions["provider_kind"])
	if providerKind == "" {
		providerKind = strings.TrimSpace(req.DimaProviderKind)
	}
	if providerKind == "" {
		providerKind = "openai-chat"
	}

	cfgPath := filepath.Join(shortHome, "model-config.json")
	if err := writeDimaModelConfig(cfgPath, providerKind, req.ProxyBaseURL, req.ServedModel, req.ContextTier); err != nil {
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("write dima model config: %w", err)
	}

	eventsRel := "agent-events.jsonl"
	stderrRel := "agent-stderr.log"
	eventsPath := filepath.Join(req.RunDir, eventsRel)
	stderrPath := filepath.Join(req.RunDir, stderrRel)

	eventsFile, err := os.OpenFile(eventsPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("create dima events log: %w", err)
	}
	stderrFile, err := os.OpenFile(stderrPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		_ = eventsFile.Close()
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("create dima stderr log: %w", err)
	}

	runCtx, cancel := runWithContextTimeout(ctx, req.Timeout)
	defer cancel()

	cmd := exec.CommandContext(
		runCtx,
		binPath,
		"--home", shortHome,
		"--model-config", cfgPath,
		"exec",
		"--json",
		"--permission", "full-access",
	)
	cmd.Dir = req.WorkspaceDir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(req.InitialPrompt)

	var stderrBuf bytes.Buffer
	cmd.Stdout = eventsFile
	cmd.Stderr = io.MultiWriter(stderrFile, &boundedBuffer{buf: &stderrBuf, limit: 256 * 1024})

	runErr := cmd.Run()
	_ = eventsFile.Close()
	_ = stderrFile.Close()

	outcome = DriverRunOutcome{
		ExitCode:   exitCodeFromErr(runErr),
		EventsFile: eventsRel,
		StderrFile: stderrRel,
	}
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		outcome.Cancelled = true
	} else if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		outcome.TimedOut = true
	}
	if runErr != nil {
		outcome.ErrorMessage = summarizeDriverError(runErr, stderrBuf.String())
	}

	sessionID := extractDimaSessionID(stderrBuf.String(), eventsPath)
	outcome.SessionID = sessionID

	if sessionID != "" {
		sessionRel := "agent-session.json"
		sessionPath := filepath.Join(req.RunDir, sessionRel)
		exportCtx, exportCancel := context.WithTimeout(context.Background(), 15*time.Second)
		exportCmd := exec.CommandContext(
			exportCtx,
			binPath,
			"--home", shortHome,
			"--model-config", cfgPath,
			"session", "export", sessionID,
			"--format", "json",
			"--output", sessionPath,
		)
		exportCmd.Dir = req.WorkspaceDir
		exportCmd.Env = env
		if exportErr := exportCmd.Run(); exportErr == nil {
			if info, statErr := os.Stat(sessionPath); statErr == nil && info.Size() > 0 {
				outcome.SessionExportFile = sessionRel
			}
		}
		exportCancel()
	}

	return outcome, nil
}

func dimaProcessEnvMap(shortHome, proxyAuthToken, testRunnerBin string) map[string]string {
	extra := map[string]string{
		"HOME":                  shortHome,
		"INFERYARD_PROXY_TOKEN": proxyAuthToken,
		"DIMCODE_UPDATE_CHECK":  "0",
		"NO_COLOR":              "1",
	}
	if bin := strings.TrimSpace(testRunnerBin); bin != "" {
		extra["INFERYARD_TEST_BIN"] = bin
	}
	return extra
}

func dimaOutputLimitsForTier(contextTier int64) (int64, int64) {
	maxOut := int64(8192)
	maxTok := int64(8192)
	if contextTier >= Tier200K {
		maxOut = 16384
		maxTok = 16384
	}
	if contextTier > 0 && maxOut > contextTier/4 {
		maxOut = max(int64(1024), contextTier/4)
		maxTok = min(maxTok, maxOut)
	}
	return maxOut, maxTok
}

func writeDimaModelConfig(path, providerKind, proxyBaseURL, servedModel string, contextTier int64) error {
	maxOut, maxTok := dimaOutputLimitsForTier(contextTier)
	cfg := map[string]any{
		"defaultModel": map[string]any{
			"providerId": "inferyard",
			"modelId":    servedModel,
		},
		"providers": []map[string]any{
			{
				"id":        "inferyard",
				"kind":      providerKind,
				"baseUrl":   proxyBaseURL,
				"apiKeyEnv": "INFERYARD_PROXY_TOKEN",
				"headers":   map[string]string{},
				"models": []map[string]any{
					{
						"id":              servedModel,
						"contextWindow":   contextTier,
						"maxOutputTokens": maxOut,
						"config": map[string]any{
							"maxTokens": maxTok,
						},
					},
				},
			},
		},
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return evidence.AtomicBytes(path, append(raw, '\n'))
}

func extractDimaSessionID(stderrText, eventsPath string) string {
	if m := dimaSessionLineRe.FindStringSubmatch(stderrText); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	f, err := os.Open(eventsPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] != '{' {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(line), &obj) != nil {
			continue
		}
		for _, key := range []string{"session_id", "sessionId", "session"} {
			if s, ok := obj[key].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func summarizeDriverError(runErr error, stderrText string) string {
	trimmed := strings.TrimSpace(stderrText)
	if trimmed != "" {
		lines := strings.Split(trimmed, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if line != "" {
				if len(line) > 240 {
					line = line[:240]
				}
				return fmt.Sprintf("%v: %s", runErr, line)
			}
		}
	}
	return runErr.Error()
}

type boundedBuffer struct {
	buf   *bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() < b.limit {
		rem := b.limit - b.buf.Len()
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}
