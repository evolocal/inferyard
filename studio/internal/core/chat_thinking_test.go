package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestThinkingProtocolPayloadByEngineFamily(t *testing.T) {
	var receivedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	cases := []struct {
		name           string
		family         string
		thinking       bool
		wantEffort     string
		wantEnable     *bool
		wantZeroBudget bool
	}{
		{"llama_off", "llama-cpp", false, "", ptr(false), true},
		{"llama_on", "llama-cpp", true, "", ptr(true), false},
		{"mlx_off", "mlx-lm", false, "", ptr(false), false},
		{"vllm_off", "vllm", false, "", ptr(false), false},
		{"external_off", "", false, "", ptr(false), false},
		{"strata_off", "strata", false, "none", nil, false},
		{"strata_on", "strata", true, "medium", nil, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			receivedBody = nil
			params := DefaultChatParams()
			params.ThinkingMode = tc.thinking
			_, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{
				Endpoint:     srv.URL,
				EngineFamily: tc.family,
				Model:        "test-model",
				Prompt:       "hello",
				Params:       params,
			}, nil, nil)
			if err != nil {
				t.Fatalf("StreamChatCompletion(%s): %v", tc.name, err)
			}
			var payload map[string]any
			if err := json.Unmarshal(receivedBody, &payload); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			if tc.wantEffort != "" {
				if payload["reasoning_effort"] != tc.wantEffort {
					t.Fatalf("reasoning_effort = %v, want %q", payload["reasoning_effort"], tc.wantEffort)
				}
				if _, ok := payload["chat_template_kwargs"]; ok {
					t.Fatalf("unexpected chat_template_kwargs for %s", tc.family)
				}
			}
			if tc.wantEnable != nil {
				kw, ok := payload["chat_template_kwargs"].(map[string]any)
				if !ok || kw["enable_thinking"] != *tc.wantEnable {
					t.Fatalf("chat_template_kwargs = %v, want enable_thinking=%v", payload["chat_template_kwargs"], *tc.wantEnable)
				}
			}
			budget, hasBudget := payload["reasoning_budget"]
			if tc.wantZeroBudget {
				if !hasBudget || budget != float64(0) {
					t.Fatalf("reasoning_budget = %v (present=%v), want 0", budget, hasBudget)
				}
			} else if hasBudget {
				t.Fatalf("unexpected reasoning_budget=%v for %s thinking=%v", budget, tc.family, tc.thinking)
			}
		})
	}
}

func TestThinkingIntentPersistsAcrossDeltasAndDBReload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, frame := range []string{
			`{"choices":[{"delta":{"reasoning_content":"hidden reasoning step"}}]}`,
			`{"choices":[{"delta":{"content":"final concise answer"},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":16,"completion_tokens":9}}`,
			`[DONE]`,
		} {
			_, _ = io.WriteString(w, "data: "+frame+"\n\n")
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer srv.Close()

	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	svc, err := New(t.Context(), Options{SettingsPath: settingsPath})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	waitDone := func(s *Service, sessID string, wantMsgs int) ChatSession {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			sess, _, sMsg, _, ok := s.ChatSessionSnapshot(sessID)
			if ok && sMsg == "" && len(sess.Messages) == wantMsgs && sess.Messages[wantMsgs-1].Status == ChatStatusDone {
				return sess
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for chat completion on %s", sessID)
		return ChatSession{}
	}

	offParams := DefaultChatParams()
	offParams.ThinkingMode = false
	snapOff, apiErr := svc.SendChatMessage(ChatSendRequest{
		Endpoint:     srv.URL,
		TargetID:     "svc-1",
		EngineFamily: "llama-cpp",
		Model:        "qwen3-8b",
		Prompt:       "first question",
		Params:       offParams,
	})
	if apiErr != nil || len(snapOff.Sessions) == 0 {
		t.Fatalf("SendChatMessage(off): %+v", apiErr)
	}
	sessID := snapOff.Sessions[0].ID
	if !snapOff.Sessions[0].Messages[1].IsThinkingHiddenByDefault() {
		t.Fatalf("initial off turn must mark ThinkingHiddenByDefault")
	}
	afterOff := waitDone(svc, sessID, 2)
	if !afterOff.Messages[1].IsThinkingHiddenByDefault() || afterOff.Messages[1].Thinking != "hidden reasoning step" || afterOff.Messages[1].Content != "final concise answer" {
		t.Fatalf("off turn lost intent or content: %+v", afterOff.Messages[1])
	}

	onParams := DefaultChatParams()
	onParams.ThinkingMode = true
	snapOn, apiErr := svc.SendChatMessage(ChatSendRequest{
		SessionID:    sessID,
		Endpoint:     srv.URL,
		TargetID:     "svc-1",
		EngineFamily: "llama-cpp",
		Model:        "qwen3-8b",
		Prompt:       "second question",
		Params:       onParams,
	})
	if apiErr != nil {
		t.Fatalf("SendChatMessage(on): %+v", apiErr)
	}
	if snapOn.Sessions[0].Messages[3].IsThinkingHiddenByDefault() {
		t.Fatalf("initial on turn must NOT mark ThinkingHiddenByDefault")
	}
	afterOn := waitDone(svc, sessID, 4)
	if afterOn.Messages[3].IsThinkingHiddenByDefault() {
		t.Fatalf("on turn unexpectedly marked hidden: %+v", afterOn.Messages[3])
	}
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	reloaded, err := New(t.Context(), Options{SettingsPath: settingsPath})
	if err != nil {
		t.Fatalf("reload New: %v", err)
	}
	defer func() { _ = reloaded.Shutdown(context.Background()) }()
	sess, _, _, _, ok := reloaded.ChatSessionSnapshot(sessID)
	if !ok || len(sess.Messages) != 4 {
		t.Fatalf("reloaded session mismatch: ok=%v len=%d", ok, len(sess.Messages))
	}
	if !sess.Messages[1].IsThinkingHiddenByDefault() {
		t.Fatalf("reloaded off turn lost ThinkingHiddenByDefault: %+v", sess.Messages[1])
	}
	if sess.Messages[3].IsThinkingHiddenByDefault() {
		t.Fatalf("reloaded on turn unexpectedly marked hidden: %+v", sess.Messages[3])
	}
}
