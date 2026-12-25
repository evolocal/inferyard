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
	"strconv"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
)

const codexBaseOverheadBytes = 36226

type codexDriver struct{}

func (codexDriver) ID() string             { return "codex" }
func (codexDriver) DisplayName() string    { return "Codex" }
func (codexDriver) BaseOverheadBytes() int { return codexBaseOverheadBytes }
func (codexDriver) DefaultProtocolMode(_ map[string]string) proxy.ProtocolMode {
	return proxy.ProtocolModeNativeResponses
}

func (d codexDriver) Detect(ctx context.Context, binaryOverride string) DriverInfo {
	info := DriverInfo{
		ID:                d.ID(),
		DisplayName:       d.DisplayName(),
		BaseOverheadBytes: d.BaseOverheadBytes(),
	}
	binPath, err := resolveBinary("codex", binaryOverride)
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

func (d codexDriver) Run(ctx context.Context, req DriverRunRequest) (DriverRunOutcome, error) {
	binPath, err := resolveBinary("codex", req.BinaryPath)
	if err != nil {
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("locate codex binary: %w", err)
	}

	codexHome := filepath.Join(req.RunDir, "codex-home")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("create codex home: %w", err)
	}

	compactLimit := req.CompactLimit
	if compactLimit <= 0 && req.ContextTier > 0 {
		compactLimit = req.ContextTier - max(int64(2048), req.ContextTier/32)
	}
	cfgPath := filepath.Join(codexHome, "config.toml")
	if err := writeCodexConfig(cfgPath, req.ServedModel, req.ProxyBaseURL, req.ContextTier, compactLimit); err != nil {
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("write codex config: %w", err)
	}

	eventsRel := "agent-events.jsonl"
	stderrRel := "agent-stderr.log"
	lastMsgRel := "agent-last-message.txt"
	eventsPath := filepath.Join(req.RunDir, eventsRel)
	stderrPath := filepath.Join(req.RunDir, stderrRel)
	lastMsgPath := filepath.Join(req.RunDir, lastMsgRel)

	eventsFile, err := os.OpenFile(eventsPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("create codex events log: %w", err)
	}
	stderrFile, err := os.OpenFile(stderrPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		_ = eventsFile.Close()
		return DriverRunOutcome{ExitCode: -1, ErrorMessage: err.Error()}, fmt.Errorf("create codex stderr log: %w", err)
	}

	env := sanitizedEnv(
		[]string{"OPENAI_", "CODEX_", "ANTHROPIC_", "GEMINI_"},
		map[string]string{
			"CODEX_HOME":            codexHome,
			"INFERYARD_PROXY_TOKEN": req.ProxyAuthToken,
			"NO_COLOR":              "1",
		},
	)

	runCtx, cancel := runWithContextTimeout(ctx, req.Timeout)
	defer cancel()

	cmd := exec.CommandContext(
		runCtx,
		binPath,
		"exec",
		"--json",
		"--strict-config",
		"--web-search", "disabled",
		"--no-read-memories",
		"--no-subagents",
		"--ephemeral",
		"--ignore-rules",
		"--color", "never",
		"--sandbox", "workspace-write",
		"--cd", req.WorkspaceDir,
		"-o", lastMsgPath,
		"-",
	)
	cmd.Dir = req.WorkspaceDir
	cmd.Env = env
	// Feed prompt via stdin ("-") so large prompts never exceed OS argv limits.
	cmd.Stdin = strings.NewReader(req.InitialPrompt)

	var stderrBuf bytes.Buffer
	cmd.Stdout = eventsFile
	cmd.Stderr = io.MultiWriter(stderrFile, &boundedBuffer{buf: &stderrBuf, limit: 256 * 1024})

	runErr := cmd.Run()
	_ = eventsFile.Close()
	_ = stderrFile.Close()

	outcome := DriverRunOutcome{
		ExitCode:   exitCodeFromErr(runErr),
		EventsFile: eventsRel,
		StderrFile: stderrRel,
		SessionID:  extractCodexSessionID(eventsPath),
	}
	if info, statErr := os.Stat(lastMsgPath); statErr == nil && info.Mode().IsRegular() {
		outcome.LastMessageFile = lastMsgRel
	}
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		outcome.Cancelled = true
	} else if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		outcome.TimedOut = true
	}
	if runErr != nil {
		outcome.ErrorMessage = summarizeDriverError(runErr, stderrBuf.String())
	}
	return outcome, nil
}

func writeCodexConfig(path, servedModel, proxyBaseURL string, contextTier, compactLimit int64) error {
	// approval_policy = "never" ensures codex exec never auto-rejects sandboxed commands.
	var b strings.Builder
	fmt.Fprintf(&b, "model = %s\n", strconv.Quote(servedModel))
	b.WriteString("model_provider = \"inferyard_proxy\"\n")
	b.WriteString("approval_policy = \"never\"\n")
	if contextTier > 0 {
		fmt.Fprintf(&b, "model_context_window = %d\n", contextTier)
	}
	if compactLimit > 0 {
		fmt.Fprintf(&b, "model_auto_compact_token_limit = %d\n", compactLimit)
	}
	b.WriteString("\n[model_providers.inferyard_proxy]\n")
	b.WriteString("name = \"InferYard Proxy\"\n")
	fmt.Fprintf(&b, "base_url = %s\n", strconv.Quote(proxyBaseURL))
	b.WriteString("wire_api = \"responses\"\n")
	b.WriteString("env_key = \"INFERYARD_PROXY_TOKEN\"\n")
	return evidence.AtomicBytes(path, []byte(b.String()))
}

func extractCodexSessionID(eventsPath string) string {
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
		for _, key := range []string{"thread_id", "session_id", "conversation_id"} {
			if s, ok := obj[key].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
