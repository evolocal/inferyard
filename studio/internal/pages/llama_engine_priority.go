package pages

import (
	"cmp"

	"inferyard/studio/internal/core"
)

func starterLlamaEngineBlocked(mHay string, e core.EngineAsset, chk core.EngineEligibility, hasChk bool) bool {
	if hasChk && chk.State == core.EngineCheckIneligible {
		return true
	}
	if hasAnySubstring(mHay, "ptq1_0", "pq2_0", "ptq1", "pq2") {
		return false
	}
	verEng := pick(hasChk, core.EngineWithVerifiedVersion(e, chk), e)
	if dlHas(mHay, "qwen4") && !core.SupportsQwen4LlamaEngine(verEng) {
		return true
	}
	return hasAnySubstring(mHay, "muse-glimmer", "inkling-2", "inkling2") && !core.SupportsInkling2LlamaEngine(verEng)
}

func svcEngineOptionRank(s *viewState, o selectOpt) int {
	if o.Value == s.engine {
		return 0
	}
	fam := trim(s.serviceParamsEngineFamily(o.Value))
	r := cmp.Or(engineFamilyPriority[fam], 7) * 2
	if fam == "llama-cpp" {
		eng, ok := s.findEngineAsset(o.Value)
		if (ok && core.IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution)) || (!ok && core.IsPrismLlamaEngine(o.Value, "", "")) {
			r++
		}
	}
	return r
}
