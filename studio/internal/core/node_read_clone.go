package core

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneStrings(src []string) []string {
	if src == nil {
		return nil
	}
	out := make([]string, len(src))
	copy(out, src)
	return out
}

func cloneEngineStateFast(st EngineState) EngineState {
	st.RuntimeMemoryGB = clonePtr(st.RuntimeMemoryGB)
	st.GPULayers = clonePtr(st.GPULayers)
	st.Threads = clonePtr(st.Threads)
	st.ExtraArgs = cloneStrings(st.ExtraArgs)
	st.Command = cloneStrings(st.Command)
	if st.Error != nil {
		st.Error = clone(st.Error)
	}
	return st
}

func cloneEngineStatesFast(src []EngineState) []EngineState {
	if src == nil {
		return nil
	}
	out := make([]EngineState, len(src))
	for i := range src {
		out[i] = cloneEngineStateFast(src[i])
	}
	return out
}

func cloneServiceExitNoticesFast(src []ServiceExitNotice) []ServiceExitNotice {
	if src == nil {
		return nil
	}
	out := make([]ServiceExitNotice, len(src))
	for i, n := range src {
		n.GPULayers = clonePtr(n.GPULayers)
		n.Threads = clonePtr(n.Threads)
		n.ExitCode = clonePtr(n.ExitCode)
		n.ExtraArgs = cloneStrings(n.ExtraArgs)
		n.LogTail = cloneStrings(n.LogTail)
		out[i] = n
	}
	return out
}

func cloneRunTaskFast(t RunTask) RunTask {
	t.CandidatePath = clonePtr(t.CandidatePath)
	t.ConfigPath = clonePtr(t.ConfigPath)
	t.ResumeFrom = clonePtr(t.ResumeFrom)
	t.Bundle = clonePtr(t.Bundle)
	t.RunId = clonePtr(t.RunId)
	t.RunPath = clonePtr(t.RunPath)
	t.StartedAt = clonePtr(t.StartedAt)
	t.FinishedAt = clonePtr(t.FinishedAt)
	if t.Exit != nil {
		t.Exit = clone(t.Exit)
	}
	if t.Error != nil {
		t.Error = clone(t.Error)
	}
	if t.ContextSpeed != nil {
		t.ContextSpeed = clone(t.ContextSpeed)
	}
	return t
}

func cloneRunTasksFast(src []RunTask) []RunTask {
	if src == nil {
		return nil
	}
	out := make([]RunTask, len(src))
	for i := range src {
		out[i] = cloneRunTaskFast(src[i])
	}
	return out
}

func cloneNodeRuntimeSlice(s NodeRuntimeSlice) NodeRuntimeSlice {
	s.Services = cloneEngineStatesFast(s.Services)
	s.PrimaryState = cloneEngineStateFast(s.PrimaryState)
	s.ExitNotices = cloneServiceExitNoticesFast(s.ExitNotices)
	s.Tasks = cloneRunTasksFast(s.Tasks)
	return s
}
