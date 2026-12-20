package flagparse

import (
	"regexp"
	"testing"
)

func TestFlagParseHelpers(t *testing.T) {
	out := map[string]string{}
	ExtractFlagTable(
		[]string{"-c", "16384", "-fa", "-md=/tmp/models/draft.gguf", "--no-cache"},
		map[string][]string{
			"context_size":    {"-c", "--ctx-size"},
			"flash_attention": {"-fa"},
			"draft_model":     {"-md"},
			"no_cache":        {"--no-cache"},
		},
		map[string]bool{"-fa": true},
		map[string]bool{"--no-cache": true},
		out,
	)
	if out["context_size"] != "16384" || out["flash_attention"] != "on" || out["no_cache"] != "on" {
		t.Fatalf("unexpected extracted flags: %+v", out)
	}
	if got := PathBasename(`C:\models\draft.gguf`); got != "draft.gguf" {
		t.Fatalf("PathBasename = %q, want draft.gguf", got)
	}
	if v, ok := ParsePositiveIntString(" 4096 "); !ok || v != "4096" {
		t.Fatalf("ParsePositiveIntString failed: %q %v", v, ok)
	}
	re := regexp.MustCompile(`max_ctx=(\d+)`)
	if got := LastSubmatch(re, "max_ctx=1024\nmax_ctx=8192"); got != "8192" {
		t.Fatalf("LastSubmatch = %q, want 8192", got)
	}
}
