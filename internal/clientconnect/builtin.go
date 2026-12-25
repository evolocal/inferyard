package clientconnect

import "fmt"

var builtinDeclarativeSpecs = []ClientSpec{
	{
		SchemaVersion: ClientSpecSchemaVersion,
		ID:            "dima",
		DisplayName:   "Dima",
		Description:   "Connect the Dima coding agent CLI to InferYard's local gateway via a dedicated model config file.",
		WebsiteURL:    "https://github.com/arcships/dim",
		Kind:          ClientKindCLI,
		WireAPI:       WireAPIChatCompletions,
		Priority:      20,
		Detect: ClientDetectSpec{
			Binary:               "dima",
			VersionArgs:          []string{"--version"},
			ConfigPath:           "~/.inferyard/clients/dima-model-config.json",
			ConfiguredSubstrings: []string{`"inferyard"`, `"openai-chat"`},
		},
		ConfigWrite: ClientWriteSpec{
			Mode:       "file_template",
			Path:       "~/.inferyard/clients/dima-model-config.json",
			ProviderID: "inferyard",
			Template: `{
  "defaultModel": {
    "providerId": "inferyard",
    "modelId": "{{current_model}}"
  },
  "providers": [
    {
      "id": "inferyard",
      "kind": "openai-chat",
      "baseUrl": "{{gateway_base_url}}",
      "apiKeyEnv": "INFERYARD_API_KEY",
      "headers": {},
      "models": [
        {
          "id": "{{current_model}}",
          "contextWindow": 131072,
          "maxOutputTokens": 8192,
          "config": {
            "maxTokens": 4096
          }
        }
      ]
    }
  ]
}`,
		},
		CommandTemplate: "INFERYARD_API_KEY=not-needed dima --model-config {{config_path}}",
		Launch: &ClientLaunchSpec{
			Interactive: true,
			Env:         map[string]string{"INFERYARD_API_KEY": "{{api_key}}"},
			Args:        []string{"--model-config", "{{config_path}}"},
		},
	},
	{
		SchemaVersion: ClientSpecSchemaVersion,
		ID:            "codex",
		DisplayName:   "Codex",
		Description:   "Connect OpenAI Codex CLI to InferYard's local gateway using the Responses API.",
		WebsiteURL:    "https://github.com/openai/codex",
		Kind:          ClientKindCLI,
		WireAPI:       WireAPIResponses,
		Priority:      30,
		Detect: ClientDetectSpec{
			Binary:               "codex",
			VersionArgs:          []string{"--version"},
			ConfigPath:           "~/.codex/config.toml",
			ConfiguredSubstrings: []string{"[model_providers.inferyard]"},
		},
		ConfigWrite: ClientWriteSpec{
			Mode:        "toml_section",
			Path:        "~/.codex/config.toml",
			ProviderID:  "inferyard",
			TOMLSection: "model_providers.inferyard",
			Template: `name = "InferYard"
base_url = "{{gateway_base_url}}"
wire_api = "responses"
env_key = "INFERYARD_API_KEY"`,
		},
		CommandTemplate: `INFERYARD_API_KEY=not-needed codex -c 'model_provider="inferyard"' -c 'model="{{current_model}}"'`,
		Launch: &ClientLaunchSpec{
			Interactive: true,
			Env:         map[string]string{"INFERYARD_API_KEY": "{{api_key}}"},
			Args:        []string{"-c", `model_provider="inferyard"`, "-c", `model="{{current_model}}"`},
		},
	},
	{
		SchemaVersion: ClientSpecSchemaVersion,
		ID:            "pi",
		DisplayName:   "Pi",
		Description:   "Connect the Pi coding agent CLI to InferYard's local gateway via ~/.pi/agent/models.json.",
		WebsiteURL:    "https://github.com/earendil-works/pi",
		Kind:          ClientKindCLI,
		WireAPI:       WireAPIChatCompletions,
		Priority:      40,
		Detect: ClientDetectSpec{
			Binary:               "pi",
			VersionArgs:          []string{"--version"},
			ConfigPath:           "~/.pi/agent/models.json",
			ConfiguredSubstrings: []string{`"inferyard"`, `"openai-completions"`},
		},
		ConfigWrite: ClientWriteSpec{
			Mode:       "json_merge",
			Path:       "~/.pi/agent/models.json",
			ProviderID: "inferyard",
			JSONPath:   []string{"providers", "inferyard"},
			Template: `{
  "baseUrl": "{{gateway_base_url}}",
  "api": "openai-completions",
  "apiKey": "not-needed",
  "compat": {
    "supportsDeveloperRole": false,
    "maxTokensField": "max_tokens"
  },
  "models": [
    {
      "id": "{{current_model}}",
      "name": "InferYard ({{current_model}})",
      "contextWindow": 131072,
      "maxTokens": 8192
    }
  ]
}`,
		},
		CommandTemplate: "pi --model inferyard/{{current_model}}",
		Launch: &ClientLaunchSpec{
			Interactive: true,
			Args:        []string{"--model", "inferyard/{{current_model}}"},
		},
	},
	{
		SchemaVersion: ClientSpecSchemaVersion,
		ID:            "dsh",
		DisplayName:   "DSH",
		Description:   "Connect DeepSeek Harness (dsh) to InferYard's local gateway via ~/.dsh/cordis.patch.yml.",
		WebsiteURL:    "https://github.com/deepseek-ai/deepseek-harness",
		Kind:          ClientKindCLI,
		WireAPI:       WireAPIChatCompletions,
		Priority:      50,
		Detect: ClientDetectSpec{
			Binary:               "dsh",
			VersionArgs:          []string{"--version"},
			ConfigPath:           "~/.dsh/cordis.patch.yml",
			ConfiguredSubstrings: []string{"llm-pi-ai-inferyard", "openai-completions"},
		},
		ConfigWrite: ClientWriteSpec{
			Mode:       "yaml_delimited_block",
			Path:       "~/.dsh/cordis.patch.yml",
			ProviderID: "inferyard",
			Template: `- insert:
    - id: llm-pi-ai-inferyard
      name: '@deepseek-ai/dsh-llm-pi-ai/provider'
      config:
        provider: inferyard
        displayName: "InferYard"
        apiKeyEnv: INFERYARD_API_KEY
        api: openai-completions
        baseURL: "{{gateway_base_url}}"
        compat:
          maxTokensField: max_tokens
        models:
          - id: "{{current_model}}"
            name: "InferYard ({{current_model}})"
            contextWindow: 131072
            maxTokens: 8192
            input: [text]`,
		},
		CommandTemplate: "INFERYARD_API_KEY=not-needed dsh web",
		Launch: &ClientLaunchSpec{
			Interactive: true,
			Env:         map[string]string{"INFERYARD_API_KEY": "{{api_key}}"},
			Args:        []string{"web"},
		},
	},
}

func init() {
	for i := range builtinDeclarativeSpecs {
		spec := builtinDeclarativeSpecs[i]
		conn, err := NewDeclarativeConnector(&spec, false)
		if err != nil {
			panic(fmt.Sprintf("clientconnect: invalid built-in spec %q: %v", spec.ID, err))
		}
		if err := RegisterBuiltin(conn); err != nil {
			panic(fmt.Sprintf("clientconnect: register built-in %q: %v", spec.ID, err))
		}
	}
}
