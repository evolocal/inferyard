package pages

func (s *viewState) refreshMemorySummary() {
	svcIf(s.service != nil, func() { s.memorySummary = s.service.CurrentServiceMemorySummary() }, func() { s.memorySummary = s.memorySummaryForPool(s.localHardwareMemoryBudget(false)) })
}
