package analysis

import (
	"slices"
	"testing"
)

func TestWindowsEnvironmentQualificationAndPowerPolicy(t *testing.T) {
	winSnap := func(ac any, plan any) map[string]any {
		m := map[string]any{
			"platform":           "Windows",
			"ac_online":          ac,
			"kernel":             "10.0.26100",
			"architecture":       "amd64",
			"cpu_model":          "AMD Ryzen 9 9950X",
			"logical_cpus":       int64(32),
			"memory_total_bytes": int64(64) << 30,
			"swap_pages":         map[string]any{},
		}
		if plan != nil {
			m["power_plan"] = plan
		}
		return m
	}

	reqs := []map[string]any{{
		"request_id":      "r1",
		"execution_state": "completed",
		"t_send_ns":       int64(100_000_000),
		"t_terminal_ns":   int64(900_000_000),
	}}
	pol := map[string]any{"max_external_interval_seconds": 1.0, "max_external_cpu_percent": 20.0}

	t.Run("stable_windows_host_qualifies_without_cpufreq", func(t *testing.T) {
		mc, err := MeasurementContext(MeasurementContextInput{
			Start:          SealedArtifact{Sealed: true, Snapshot: winSnap(true, "high_performance")},
			End:            SealedArtifact{Sealed: true, Snapshot: winSnap(true, "high_performance")},
			EnvironmentLog: SealedArtifact{Sealed: true, Records: []map[string]any{{"monotonic_ns": int64(500_000_000), "snapshot": winSnap(true, "high_performance")}}},
			ScheduleLog:    SealedArtifact{Sealed: true, Records: []map[string]any{{"scheduled_ns": int64(0), "actual_ns": int64(1), "late_ns": int64(1), "collector_work_ns": int64(10)}}},
			ExternalCPULog: SealedArtifact{Sealed: true, Records: []map[string]any{
				mkExtRec(ExternalCPUWindowsPDHSource, 0, []int64{0, 0, 0, 0}, 0, 10_000_000, "win-boot-1", nil),
				mkExtRec(ExternalCPUWindowsPDHSource, 1_000_000_000, []int64{1_000_000, 0, 500_000, 8_500_000}, 1_000_000, 10_000_000, "win-boot-1", nil),
			}},
			Config: map[string]any{
				"conditions": map[string]any{"ac_online": true, "power_plan": "high_performance"},
				"telemetry":  map[string]any{"interval_ms": int64(500)},
				"endpoint":   map[string]any{"server_pid": int64(42), "process_start_ticks": int64(100)},
			},
			PerformancePolicy: pol,
			Requests:          reqs,
		})
		if err != nil {
			t.Fatalf("MeasurementContext(windows): %v", err)
		}
		env := asMap(mc["environment"])
		qual := asMap(mc["environment_qualification"])
		if env["stable_observed_environment"] != true {
			t.Fatalf("expected stable_observed_environment=true, got env=%#v", env)
		}
		if qual["eligible"] != true {
			t.Fatalf("expected environment_qualification.eligible=true, got qual=%#v", qual)
		}
		if env["comparison_eligible"] != false || mc["performance_comparison_eligible"] != false {
			t.Fatalf("single-trial comparison_eligible contract must remain false: env=%v mc=%v", env["comparison_eligible"], mc["performance_comparison_eligible"])
		}
		ext := asMap(mc["external_cpu"])
		if ext["source"] != ExternalCPUWindowsPDHSource || ext["observed_max_percent"] != 5.0 {
			t.Fatalf("unexpected windows PDH external cpu reduction: %#v", ext)
		}
	})

	t.Run("windows_without_optional_power_plan_qualifies", func(t *testing.T) {
		env, err := assessEnvironment(
			winSnap(true, nil),
			winSnap(true, nil),
			[]dict{{"monotonic_ns": int64(500_000_000), "snapshot": winSnap(true, nil)}},
			dict{"ac_online": true},
			reqs,
		)
		if err != nil {
			t.Fatalf("assessEnvironment: %v", err)
		}
		if env["stable_observed_environment"] != true {
			t.Fatalf("expected stable_observed_environment=true, got %#v", env)
		}
	})

	t.Run("windows_power_plan_change_disqualifies", func(t *testing.T) {
		env, err := assessEnvironment(
			winSnap(true, "high_performance"),
			winSnap(true, "power_saver"),
			[]dict{{"monotonic_ns": int64(500_000_000), "snapshot": winSnap(true, "high_performance")}},
			dict{"ac_online": true, "power_plan": "high_performance"},
			reqs,
		)
		if err != nil {
			t.Fatalf("assessEnvironment: %v", err)
		}
		reasons := env["reasons"].([]string)
		if env["stable_observed_environment"] != false || !slices.Contains(reasons, "environment_changed:power_plan") || !slices.Contains(reasons, "windows_power_policy_changed:power_plan") {
			t.Fatalf("expected power_plan change disqualification, got %#v", env)
		}
	})

	t.Run("windows_psutil_3tuple_and_4tuple_external_cpu", func(t *testing.T) {
		ep := map[string]any{"server_pid": int64(42), "process_start_ticks": int64(100)}
		recs3 := []map[string]any{
			mkExtRec(ExternalCPUWindowsPsutilSource, 0, []int64{0, 0, 0}, 0, 1_000_000, "w1", nil),
			mkExtRec(ExternalCPUWindowsPsutilSource, 200_000_000, []int64{250_000, 150_000, 600_000}, 200_000, 1_000_000, "w1", nil),
		}
		red3, err := reduceExternalCPU(recs3, ep, 200, 0, false)
		if err != nil {
			t.Fatalf("reduceExternalCPU(windows 3-tuple): %v", err)
		}
		if red3["observed_max_percent"] != 20.0 {
			t.Fatalf("unexpected 3-tuple observed_max_percent: %#v", red3)
		}
	})
}
