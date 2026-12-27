package core

import (
	"cmp"
	"strings"
	"unicode/utf8"
)

func streamDeltaText(d object, fallbackKey string) string {
	if t := str(text(d["text"])); t != "" {
		return t
	}
	if fallbackKey != "" {
		return str(text(d[fallbackKey]))
	}
	return ""
}

func (a *aggregate) resetRequestStreamState(req string, c *CaseProgress, dirtyContent, dirtyReasoning map[string]int) {
	delete(a.partials, req)
	delete(a.reasoningPartials, req)
	delete(a.reasoningRunes, req)
	delete(dirtyContent, req)
	delete(dirtyReasoning, req)
	if c != nil {
		c.Response, c.ReasoningResponse, c.ReasoningChars = nil, nil, 0
	}
}

func (a *aggregate) appendContentDelta(req string, i int, delta string, dirty map[string]int) {
	if delta == "" {
		return
	}
	if a.partials == nil {
		a.partials = map[string]*strings.Builder{}
	}
	if a.partials[req] == nil {
		a.partials[req] = &strings.Builder{}
	}
	if buf := a.partials[req]; maxLiveCaseResponseBytes > buf.Len() {
		buf.WriteString(truncateUTF8Bytes(delta, maxLiveCaseResponseBytes-buf.Len()))
	}
	dirty[req] = i
}

func (a *aggregate) appendReasoningDelta(req string, i int, delta string, dirty map[string]int) {
	if delta == "" {
		return
	}
	if a.reasoningPartials == nil {
		a.reasoningPartials = map[string]*strings.Builder{}
	}
	if a.reasoningRunes == nil {
		a.reasoningRunes = map[string]int{}
	}
	a.reasoningRunes[req] += utf8.RuneCountInString(delta)
	if a.reasoningPartials[req] == nil {
		a.reasoningPartials[req] = &strings.Builder{}
	}
	if buf := a.reasoningPartials[req]; maxLiveCaseResponseBytes > buf.Len() {
		buf.WriteString(truncateUTF8Bytes(delta, maxLiveCaseResponseBytes-buf.Len()))
	}
	dirty[req] = i
}

func (a *aggregate) finishRequestStreamState(req string, c *CaseProgress, d object, dirtyContent, dirtyReasoning map[string]int) {
	c.Response, c.ReasoningResponse, c.ReasoningChars = nil, nil, 0
	if content := str(text(d["content"])); content != "" {
		c.Response = ptr(truncateUTF8Bytes(content, maxLiveCaseResponseBytes))
	} else if buf := a.partials[req]; buf != nil && buf.Len() > 0 {
		c.Response = ptr(buf.String())
	}
	if reasoning := cmp.Or(str(text(d["reasoning"])), str(text(d["reasoning_content"]))); reasoning != "" {
		c.ReasoningResponse = ptr(truncateUTF8Bytes(reasoning, maxLiveCaseResponseBytes))
		c.ReasoningChars = utf8.RuneCountInString(reasoning)
	} else if buf := a.reasoningPartials[req]; buf != nil && buf.Len() > 0 {
		textVal := buf.String()
		c.ReasoningResponse = ptr(textVal)
		c.ReasoningChars = max(a.reasoningRunes[req], utf8.RuneCountInString(textVal))
	}
	delete(a.partials, req)
	delete(a.reasoningPartials, req)
	delete(a.reasoningRunes, req)
	delete(dirtyContent, req)
	delete(dirtyReasoning, req)
}

func (a *aggregate) flushDirtyStreamState(dirtyContent, dirtyReasoning map[string]int) {
	for req, idx := range dirtyContent {
		if buf := a.partials[req]; buf != nil && buf.Len() > 0 {
			a.Progress.Cases[idx].Response = ptr(buf.String())
		}
	}
	for req, idx := range dirtyReasoning {
		if buf := a.reasoningPartials[req]; buf != nil && buf.Len() > 0 {
			textVal := buf.String()
			a.Progress.Cases[idx].ReasoningResponse = ptr(textVal)
			a.Progress.Cases[idx].ReasoningChars = max(a.reasoningRunes[req], utf8.RuneCountInString(textVal))
		}
	}
}
