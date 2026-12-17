package pages

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

func TestStopConfirmationAndRemoteDestructiveGuards(t *testing.T) {
	s := testState()
	s.task.stage = "bind"
	s.engineState = core.EngineState{State: "running", Pid: 42, StartTicks: 111, Endpoint: "http://127.0.0.1:48857"}
	stops := 0
	s.stopEngineAPI = func() (core.EngineState, *core.ApiError) {
		s.engineState.State = "stopping"
		stops++
		return s.engineState, nil
	}
	tt := testUI(func() { ui.Column().Children(func() { s.serviceViewWithBar(true) }) }, 1120, 1200)
	click(t, tt, "停止服务")
	tt.Frame()
	s.engineState = core.EngineState{State: "running", Pid: 43, StartTicks: 222}
	tt.Frame()
	_ = tt.Click("确认停止服务")
	tt.Frame()
	if stops != 0 {
		t.Fatalf("replacement engine was stopped %d times", stops)
	}

	rs := readyState("benchmarks")
	rs.nodes.activeID = "node-remote-1"
	rs.nodes.snapshots = []core.NodeSnapshot{{
		Record:   core.NodeRecord{NodeID: "node-remote-1", DisplayName: "GPU Box"},
		Online:   true,
		Services: []core.EngineState{{ServiceID: "svc-remote-1", State: "running", ModelName: "Qwen3-8B"}},
		Jobs:     []core.RemoteNodeJob{{Task: core.RunTask{TaskId: "job-remote-1", State: "running"}}},
	}}
	rs.tasks = []core.RunTask{{TaskId: "local-run-1", State: "running"}}
	cancelReq := destructiveRequest{kind: string(destructiveCancelRun), id: "job-remote-1"}
	stopReq := destructiveRequest{kind: string(destructiveStopService), id: "svc-remote-1"}
	if !rs.destructiveTargetValid(cancelReq) || rs.destructiveTargetValid(stopReq) {
		t.Fatal("running remote job must allow cancel and block service stop")
	}
	rs.nodes.snapshots[0].Jobs[0].Task.State = "done"
	if rs.destructiveTargetValid(cancelReq) || !rs.destructiveTargetValid(stopReq) {
		t.Fatal("completed remote job must disallow cancel and allow service stop")
	}
	rs.nodes.snapshots[0].Jobs[0].Task.State, rs.nodes.snapshots[0].Online = "running", false
	if rs.destructiveTargetValid(cancelReq) || rs.destructiveTargetValid(stopReq) {
		t.Fatal("offline remote node must disallow destructive actions")
	}
}
