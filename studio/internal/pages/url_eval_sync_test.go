package pages

import (
	"testing"

	"inferyard/studio/internal/inferyard"
)

func TestURLEvalSyncBumpsUIRevOnceWhenAsyncOutcomeApplies(t *testing.T) {
	s := testState()
	src := "https://hf.co/unsloth/Qwen3-8B-GGUF"
	res := &modelResolveState{reqID: 1, resolving: true, source: src, mailbox: &modelResolveMailbox{latest: 1}}
	panel := &urlEvalPanelState{}
	ins := inferyard.ModelInspectResult{Repository: "unsloth/Qwen3-8B-GGUF"}
	res.mailbox.pending = &modelResolveOutcome{reqID: 1, source: src, inspect: &ins}
	urlPtr, tokPtr := src, ""
	before := s.revSig().Peek()
	gotURL, gotTok := s.urlEvalSync(res, panel, &urlPtr, &tokPtr, src, "", "")
	if gotURL != src || gotTok != "" || panel.inspect == nil || res.resolving {
		t.Fatalf("outcome not applied: url=%q tok=%q inspect=%v resolving=%v", gotURL, gotTok, panel.inspect != nil, res.resolving)
	}
	if got := s.revSig().Peek(); got != before+1 {
		t.Fatalf("applied outcome must bump UI rev once: before=%d after=%d", before, got)
	}
	s.urlEvalSync(res, panel, &urlPtr, &tokPtr, src, "", "")
	if got := s.revSig().Peek(); got != before+1 {
		t.Fatalf("pass without a new outcome must not bump UI rev: before=%d after=%d", before+1, got)
	}
}
