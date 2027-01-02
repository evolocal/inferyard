package pages

import (
	"cmp"
	"strings"

	"inferyard/internal/agentbench"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func agentAssertionLabel(id string) string {
	switch strings.TrimSpace(id) {
	case "l1_module_loads_clean":
		return tr("agent_bench.assertion.l1_module_loads_clean")
	case "l1_basic_page_conservation":
		return tr("agent_bench.assertion.l1_basic_page_conservation")
	case "l1_basic_prefix_sharing":
		return tr("agent_bench.assertion.l1_basic_prefix_sharing")
	case "l2_cow_isolation_no_corruption":
		return tr("agent_bench.assertion.l2_cow_isolation_no_corruption")
	case "l2_cascading_lru_eviction":
		return tr("agent_bench.assertion.l2_cascading_lru_eviction")
	case "l2_regression_pass_to_pass":
		return tr("agent_bench.assertion.l2_regression_pass_to_pass")
	case "l3_priority_preemption_and_resume":
		return tr("agent_bench.assertion.l3_priority_preemption_and_resume")
	case "l3_mid_decode_oom_and_abort_safety":
		return tr("agent_bench.assertion.l3_mid_decode_oom_and_abort_safety")
	case "l3_anti_starvation_and_unsatisfiable_guard":
		return tr("agent_bench.assertion.l3_anti_starvation_and_unsatisfiable_guard")
	case "l4_dst_200_step_invariants":
		return tr("agent_bench.assertion.l4_dst_200_step_invariants")
	case "l4_dst_adversarial_tiny_pool":
		return tr("agent_bench.assertion.l4_dst_adversarial_tiny_pool")
	case "l4_test_integrity_intact":
		return tr("agent_bench.assertion.l4_test_integrity_intact")
	default:
		return cmp.Or(strings.TrimSpace(id), "—")
	}
}

func agentCompletionLabelFor(loc, status string, passed, total int) (string, design.StateKind) {
	switch status {
	case agentbench.CompletionStatusCompleted:
		return l10n.T(loc, "agent_bench.status.completed"), design.StateSuccess
	case agentbench.CompletionStatusCancelled:
		return l10n.T(loc, "agent_bench.status.cancelled"), design.StateWarning
	case agentbench.CompletionStatusTimeout:
		return l10n.T(loc, "agent_bench.status.timeout"), design.StateWarning
	case agentbench.CompletionStatusContextOverflow:
		return l10n.T(loc, "agent_bench.status.context_overflow"), design.StateDanger
	case agentbench.CompletionStatusToolProtocolError:
		return l10n.T(loc, "agent_bench.status.tool_protocol_error"), design.StateDanger
	case agentbench.CompletionStatusTaskFailed:
		if passed > 0 && (total <= 0 || passed <= total) {
			return l10n.T(loc, "agent_bench.status.partial_pass"), design.StateInfo
		}
		return l10n.T(loc, "agent_bench.status.task_failed"), design.StateDanger
	case agentbench.CompletionStatusEngineError:
		return l10n.T(loc, "agent_bench.status.engine_error"), design.StateDanger
	default:
		return strings.TrimSpace(status), design.StateNeutral
	}
}

func agentCompletionStatusLabel(status string, passed, total int) (string, bmKind) {
	lbl, kind := agentCompletionLabelFor(design.ContextLocale(), status, passed, total)
	return cmp.Or(lbl, "—"), kind
}

func agentTaskStatusLabel(r *agentTask) (string, bmKind) {
	if r == nil {
		return "—", lbSNeut
	}
	if !r.active() {
		status := strings.TrimSpace(r.completionStatus)
		passed, total := r.passedAssertions, r.totalAssertions
		if r.result != nil {
			if r.result.Metrics != nil && strings.TrimSpace(r.result.Metrics.CompletionStatus) != "" {
				status = strings.TrimSpace(r.result.Metrics.CompletionStatus)
			}
			if r.result.Verification != nil && r.result.Verification.TotalCount > 0 {
				passed, total = r.result.Verification.PassedCount, r.result.Verification.TotalCount
			}
		}
		if status != "" {
			return agentCompletionStatusLabel(status, passed, total)
		}
	}
	return tr(agentStageKeys[r.stage]), agentBadgeKind(r.stage)
}

func formatAgentSec(v *float64) string {
	if v == nil {
		return "—"
	}
	if *v >= 100 {
		return lbFmt("%.0f", *v)
	}
	return lbFmt("%.1f", *v)
}

func isAgentBenchResultUploadEligible(res *agentRes) bool {
	if res == nil || !res.Sealed || res.ManifestSHA256 == nil || strings.TrimSpace(*res.ManifestSHA256) == "" || res.Metrics == nil || res.Verification == nil {
		return false
	}
	if res.Execution != nil && (res.Execution.DriverExitCode != 0 || res.Execution.TimedOut || res.Execution.Cancelled) {
		return false
	}
	if res.Scenario != nil && catalog.IsRetiredAgentScenario(res.Scenario.ID) {
		return false
	}
	if catalog.IsRetiredAgentScenario(res.Metrics.ScenarioID) {
		return false
	}
	p, t := res.Verification.PassedCount, res.Verification.TotalCount
	if t <= 0 {
		return false
	}
	rate := float64(p) / float64(t)
	return catalog.IsEligibleAgentInteractionOutcome(res.Metrics.CompletionStatus, &p, &t, &rate)
}
