package adapters

func applyPrismUsage(usage map[string]any, state *ResponseState) error {
	nextComp := state.CompletionTokens
	if err := setOptUsageCounter(usage, "completion_tokens", &nextComp); err != nil {
		return err
	}
	nextPrompt := state.PromptTokens
	if err := setOptUsageCounter(usage, "prompt_tokens", &nextPrompt); err != nil {
		return err
	}
	nextReasoning := state.ReasoningTokens
	if details, ok := asMap(usage["completion_tokens_details"]); ok {
		if n, ok := asNonNegInt(details["reasoning_tokens"]); ok {
			nextReasoning = int64Ptr(n)
		}
	} else if n, ok := asNonNegInt(usage["reasoning_tokens"]); ok {
		nextReasoning = int64Ptr(n)
	}
	state.CompletionTokens = nextComp
	state.PromptTokens = nextPrompt
	state.ReasoningTokens = nextReasoning
	return nil
}
