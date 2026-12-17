package pages

import (
	s "github.com/egoist/mygo/style"
	"inferyard/studio/internal/design"
)

type (
	workflowStepItem     = design.WorkflowStepItem
	workflowProgressInfo = design.WorkflowProgressInfo
	pipelineCardOptions  = design.PipelineCardOptions
)

func pipelineTargetWeights(n, current int) []float32 {
	return design.PipelineTargetWeights(n, current)
}

func pipelineStepScale(failed bool) stateColorScale {
	return design.PipelineStepScale(failed)
}

func staticStatusDot(color s.Color) { design.StaticStatusDot(color) }

func pipelineCard(spec pipelineCardOptions) {
	if spec.StepBadge == nil && spec.StepCount != "" {
		spec.StepBadge = func() {
			inlineBadge(spec.StepCount, spec.StepKind, badgeOptions{Size: sizeSM})
		}
	}
	design.PipelineCard(spec)
}

func pipelineRail(spec pipelineCardOptions) {
	design.PipelineRail(spec)
}
