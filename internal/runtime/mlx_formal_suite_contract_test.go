package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/bundles"
	"inferyard/internal/embedded"
	"inferyard/internal/osenv"
	"inferyard/internal/scoring"
)

const mlxFormalContractStubHarness = `
import importlib.util, json, sys, types
from pathlib import Path

formal_path = Path(sys.argv[1])
spec = importlib.util.spec_from_file_location("inferyard_mlx_formal_contract", formal_path)
formal = importlib.util.module_from_spec(spec)
spec.loader.exec_module(formal)

def parse_stub_tool_call(text, tools):
    data = json.loads(text.strip())
    return {"name": data["name"], "arguments": data["arguments"]}

class StubBackend:
    version = "0.32.2"
    synthetic = False
    max_model_len = 8192

    def thinking_spec(self, prompt):
        return ("<think>", "</think>", False)

    def tool_spec(self):
        return ("<tool_call>", "</tool_call>", parse_stub_tool_call)

    def prepare_prompt(self, prompt, max_tokens, *, enable_thinking=None):
        if isinstance(prompt, dict):
            if "messages" in prompt:
                msgs = prompt["messages"]
                if not isinstance(msgs, list) or not msgs:
                    raise ValueError("invalid_request")
                return prompt
            if "text" in prompt and "images" in prompt:
                return {"formatted_prompt": "<img:1>" + prompt["text"], "images": prompt["images"], "prompt_tokens": 32}
        if isinstance(prompt, str):
            return [1, 2, 3, 4]
        if isinstance(prompt, list):
            return prompt
        raise ValueError("invalid_request")

    def responses(self, prompt, max_tokens):
        if isinstance(prompt, dict) and "messages" in prompt:
            msgs = prompt["messages"]
            tools = prompt.get("tools") or []
            has_tool_reply = any(isinstance(m, dict) and m.get("role") == "tool" for m in msgs)
            if tools and not has_tool_reply:
                chunks = [
                    "<think>checking</think>",
                    '<tool_call>{"name": "run_command", ',
                    '"arguments": {"command": "ls -la"}}</tool_call>',
                ]
                for idx, chunk in enumerate(chunks, start=1):
                    yield types.SimpleNamespace(
                        text=chunk,
                        finish_reason=("stop" if idx == len(chunks) else None),
                        generation_tokens=idx,
                        prompt_tokens=64,
                    )
                return
            yield types.SimpleNamespace(text="<think>done</think>Completed inspection.", finish_reason="stop", generation_tokens=3, prompt_tokens=96)
            return
        yield types.SimpleNamespace(text="<think>ok</think>Final answer.", finish_reason="stop", generation_tokens=2, prompt_tokens=16)

    def synchronize(self):
        return None

server = formal.FormalServer(("127.0.0.1", 0), StubBackend(), "stub-mlx-model")
port = server.server_address[1]
print(f"READY {port}", flush=True)
try:
    server.serve_forever()
finally:
    server.server_close()
`

func startMaterializedMLXFormalStub(t *testing.T) string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	mat, err := embedded.MaterializeMLX(t.TempDir())
	if err != nil {
		t.Fatalf("MaterializeMLX: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, py, "-B", "-u", "-c", mlxFormalContractStubHarness, mat.FormalPath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatalf("StdoutPipe: %v", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		t.Fatalf("StderrPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start formal stub server: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	errBuf := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		var lines []string
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		errBuf <- strings.Join(lines, "\n")
	}()
	readyCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			readyCh <- sc.Text()
			return
		}
		readyCh <- ""
	}()
	select {
	case line := <-readyCh:
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "READY" {
			t.Fatalf("unexpected stub startup line %q; stderr=%s", line, <-errBuf)
		}
		port, pErr := strconv.Atoi(fields[1])
		if pErr != nil || port <= 0 {
			t.Fatalf("invalid stub port %q", line)
		}
		return fmt.Sprintf("http://127.0.0.1:%d", port)
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatalf("timed out waiting for MLX formal stub server; stderr=%s", <-errBuf)
		return ""
	}
}

func newMLXContractAdapter(t *testing.T, origin string) (*adapters.LocalEngineAdapter, M) {
	t.Helper()
	adp, err := adapters.NewLocalEngineAdapter(origin, adapters.Options{
		BindingVerifier: func(context.Context, map[string]any) (map[string]any, error) {
			return M{"pid": int64(1), "start_ticks": int64(1)}, nil
		},
		StartTicks: func(int) (int64, error) { return 1, nil },
	})
	if err != nil {
		t.Fatalf("NewLocalEngineAdapter: %v", err)
	}
	cfg := M{
		"engine":     M{"adapter": adapters.LocalOpenAIAdapterID, "family": "mlx-lm", "served_model": "stub-mlx-model"},
		"endpoint":   M{"url": origin, "server_pid": int64(1), "process_start_ticks": int64(1)},
		"model":      M{"display_name": "stub-mlx-model"},
		"conditions": M{"context_size": int64(8192)},
		"generation": M{"max_tokens": int64(256), "temperature": 0.0, "reasoning_mode": "on"},
		"execution":  M{"idle_wait_seconds": 2.0, "timeout_seconds": 10.0},
	}
	if _, err := adp.VerifyProperties(context.Background(), cfg); err != nil {
		t.Fatalf("VerifyProperties: %v", err)
	}
	return adp, cfg
}

func TestMLXFormalServerBundleWireContract(t *testing.T) {
	origin := startMaterializedMLXFormalStub(t)
	names, err := bundles.BundleNames()
	if err != nil || len(names) == 0 {
		t.Fatalf("BundleNames: names=%v err=%v", names, err)
	}
	for _, suite := range names {
		t.Run(suite, func(t *testing.T) {
			adp, cfg := newMLXContractAdapter(t, origin)
			_, _, doc, err := bundles.ResolveSpec(suite)
			if err != nil {
				t.Fatalf("ResolveSpec(%s): %v", suite, err)
			}
			cases, _ := doc["cases"].([]any)
			if len(cases) == 0 {
				t.Fatalf("bundle %s has no cases", suite)
			}
			caseDoc, _ := cases[0].(M)
			if caseDoc == nil {
				t.Fatalf("bundle %s case[0] is not a map", suite)
			}
			cat := asString(caseDoc["category"])
			prompt := asString(caseDoc["prompt"])
			switch {
			case scoring.IsOSOpsCategory(cat):
				verifyMLXFormalOSOpsContract(t, origin, caseDoc)
			case len(caseAttachments(caseDoc)) > 0:
				body, err := applyVisionAttachments(adp.RequestBody(cfg, prompt, true), caseDoc, doc, cfg, prompt)
				if err != nil {
					t.Fatalf("applyVisionAttachments(%s): %v", suite, err)
				}
				term := runMLXContractTurn(t, adp, body)
				if asString(term["execution_state"]) != "completed" || asString(term["content"]) != "Final answer." {
					t.Fatalf("suite %s vision turn failed: %+v", suite, term)
				}
			default:
				body := adp.RequestBody(cfg, prompt, true)
				term := runMLXContractTurn(t, adp, body)
				if asString(term["execution_state"]) != "completed" || asString(term["content"]) != "Final answer." || asString(term["reasoning"]) != "ok" {
					t.Fatalf("suite %s text turn failed: %+v", suite, term)
				}
			}
		})
	}
}

func verifyMLXFormalOSOpsContract(t *testing.T, origin string, caseDoc M) {
	t.Helper()
	sess, _, err := osenv.SessionFromBundleCase(caseDoc)
	if err != nil {
		t.Fatalf("SessionFromBundleCase: %v", err)
	}
	tools := osenv.ToolDefinitions()
	for _, stream := range []bool{true, false} {
		mode := fmt.Sprintf("stream=%v", stream)
		t.Run(mode, func(t *testing.T) {
			adp, cfg := newMLXContractAdapter(t, origin)
			messages := []any{
				M{"role": "system", "content": osenv.BuildSystemPrompt(sess.OS, sess.AvailableCommands)},
				M{"role": "user", "content": asString(caseDoc["prompt"])},
			}
			turn1Body := adapters.BuildToolRequestBody(adp, cfg, messages, tools, stream)
			term1 := runMLXContractTurn(t, adp, turn1Body)
			if asString(term1["execution_state"]) != "completed" {
				t.Fatalf("zh-os-ops %s turn 1 failed (error_category=%v): %+v", mode, term1["error_category"], term1)
			}
			if asString(term1["raw_finish_reason"]) != "tool_calls" {
				t.Fatalf("zh-os-ops %s turn 1 finish_reason = %q, want tool_calls", mode, term1["raw_finish_reason"])
			}
			calls := adapters.ParseToolCallMaps(term1["tool_calls"])
			if len(calls) != 1 || calls[0].Name != "run_command" {
				t.Fatalf("zh-os-ops %s turn 1 tool_calls = %+v, want single run_command", mode, calls)
			}
			var args map[string]any
			if err := json.Unmarshal([]byte(calls[0].Arguments), &args); err != nil || args["command"] != "ls -la" {
				t.Fatalf("zh-os-ops %s turn 1 arguments = %q err=%v", mode, calls[0].Arguments, err)
			}
			if asString(term1["reasoning"]) != "checking" {
				t.Fatalf("zh-os-ops %s turn 1 reasoning = %q, want checking", mode, term1["reasoning"])
			}

			messages = append(messages,
				M{"role": "assistant", "content": asString(term1["content"]), "tool_calls": adapters.ToolCallsToOpenAIMaps(calls)},
				M{"role": "tool", "tool_call_id": calls[0].ID, "name": calls[0].Name, "content": `{"ok":true,"stdout":"file.txt"}`},
			)
			turn2Body := adapters.BuildToolRequestBody(adp, cfg, messages, tools, stream)
			term2 := runMLXContractTurn(t, adp, turn2Body)
			if asString(term2["execution_state"]) != "completed" || asString(term2["raw_finish_reason"]) != "stop" || asString(term2["content"]) != "Completed inspection." {
				t.Fatalf("zh-os-ops %s turn 2 failed: %+v", mode, term2)
			}
		})
	}
}

func runMLXContractTurn(t *testing.T, adp adapters.Adapter, rawBody M) M {
	t.Helper()
	idle, err := observeService(context.Background(), adp, 2.0, nil, "formal", "")
	if err != nil || !idle {
		t.Fatalf("observeService: idle=%v err=%v", idle, err)
	}
	prepared, err := adp.PrepareRequest(rawBody)
	if err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	term, err := adp.Generate(context.Background(), prepared, 10*time.Second, func(string, M, int64) error { return nil }, nil)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return term
}

func caseAttachments(caseDoc M) []any {
	atts, _ := caseDoc["attachments"].([]any)
	return atts
}
