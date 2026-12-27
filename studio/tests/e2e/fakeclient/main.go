package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func main() {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), filepath.Ext(os.Args[0]))
	if slices.Contains(os.Args[1:], "--version") {
		fmt.Printf("%s 1.0.0-e2e\n", name)
		return
	}
	var err error
	switch name {
	case "dima":
		err = runDima()
	case "codex":
		err = runCodex()
	case "pi":
		err = runPi()
	case "dsh":
		err = runDSH()
	default:
		err = fmt.Errorf("unknown fake client %q", name)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake-client:", err)
		os.Exit(1)
	}
}

func postJSON(endpoint, auth string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("POST %s status %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func chatReply(body []byte) (string, error) {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode chat completion: %w", err)
	}
	if len(parsed.Choices) == 0 || strings.TrimSpace(parsed.Choices[0].Message.Content) == "" {
		return "", fmt.Errorf("chat completion missing assistant content: %s", strings.TrimSpace(string(body)))
	}
	return parsed.Choices[0].Message.Content, nil
}

func responsesReply(body []byte) (string, error) {
	var parsed struct {
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode responses payload: %w", err)
	}
	var texts []string
	for _, item := range parsed.Output {
		for _, part := range item.Content {
			if part.Type == "output_text" && strings.TrimSpace(part.Text) != "" {
				texts = append(texts, part.Text)
			}
		}
	}
	if len(texts) == 0 {
		return "", fmt.Errorf("responses payload missing output_text: %s", strings.TrimSpace(string(body)))
	}
	return strings.Join(texts, ""), nil
}

func sendChat(label, base, model, auth string) error {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" || strings.TrimSpace(model) == "" {
		return fmt.Errorf("%s missing base_url or model: base=%q model=%q", label, base, model)
	}
	body, err := postJSON(base+"/chat/completions", auth, map[string]any{
		"model":    model,
		"stream":   false,
		"messages": []map[string]any{{"role": "user", "content": "ping"}},
	})
	if err != nil {
		return err
	}
	reply, err := chatReply(body)
	if err != nil {
		return err
	}
	fmt.Printf("fake-client=%s base=%s model=%s auth=%t reply=%s\n", label, base, model, auth != "", reply)
	return nil
}

func runDima() error {
	return sendChat("dima", os.Getenv("DIM_BASE_URL"), os.Getenv("DIM_MODEL"), os.Getenv("DIM_API_KEY"))
}

func runCodex() error {
	var base, model string
	for i := 0; i < len(os.Args); i++ {
		if os.Args[i] != "-c" || i+1 >= len(os.Args) {
			continue
		}
		i++
		key, val, ok := strings.Cut(os.Args[i], "=")
		if !ok {
			continue
		}
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		switch key {
		case "model_providers.inferyard.base_url":
			base = val
		case "model":
			model = val
		}
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" || strings.TrimSpace(model) == "" {
		return fmt.Errorf("codex missing -c base_url/model overrides: args=%v", os.Args[1:])
	}
	auth := os.Getenv("INFERYARD_API_KEY")
	body, err := postJSON(base+"/responses", auth, map[string]any{
		"model":  model,
		"input":  "ping",
		"stream": false,
	})
	if err != nil {
		return err
	}
	reply, err := responsesReply(body)
	if err != nil {
		return err
	}
	fmt.Printf("fake-client=codex base=%s model=%s auth=%t reply=%s\n", base, model, auth != "", reply)
	return nil
}

func runPi() error {
	var modelArg string
	for i := 0; i < len(os.Args); i++ {
		if os.Args[i] == "--model" && i+1 < len(os.Args) {
			modelArg = os.Args[i+1]
		}
	}
	provider, model, ok := strings.Cut(modelArg, "/")
	if !ok || provider != "inferyard" || strings.TrimSpace(model) == "" {
		return fmt.Errorf("pi unexpected --model %q", modelArg)
	}
	agentDir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR"))
	if agentDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		agentDir = filepath.Join(home, ".pi", "agent")
	}
	raw, err := os.ReadFile(filepath.Join(agentDir, "models.json"))
	if err != nil {
		return err
	}
	var doc struct {
		Providers map[string]struct {
			BaseURL string `json:"baseUrl"`
			APIKey  string `json:"apiKey"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	prov, ok := doc.Providers["inferyard"]
	if !ok || strings.TrimSpace(prov.BaseURL) == "" {
		return fmt.Errorf("pi models.json missing inferyard provider")
	}
	return sendChat("pi", prov.BaseURL, model, prov.APIKey)
}

func parseDSHConfig(text string) (string, string) {
	var base, model string
	inModels := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "baseURL:") {
			base = strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "baseURL:")), `"'`)
		}
		if trimmed == "models:" {
			inModels = true
			continue
		}
		if inModels && strings.HasPrefix(trimmed, "- id:") {
			model = strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "- id:")), `"'`)
			break
		}
	}
	return base, model
}

func runDSH() error {
	dshHome := strings.TrimSpace(os.Getenv("DSH_HOME"))
	if dshHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dshHome = filepath.Join(home, ".dsh")
	}
	raw, err := os.ReadFile(filepath.Join(dshHome, "cordis.patch.yml"))
	if err != nil {
		return err
	}
	base, model := parseDSHConfig(string(raw))
	return sendChat("dsh", base, model, os.Getenv("INFERYARD_API_KEY"))
}
