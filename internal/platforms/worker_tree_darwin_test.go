//go:build darwin

package platforms

import "testing"

func TestDarwinEphemeralTelemetryProbeMatching(t *testing.T) {
	const rootPID = 4242
	ioreg := LiveProcessSnapshot{
		PID: 4300, Executable: "/usr/sbin/ioreg",
		Argv: []string{"ioreg", "-l", "-w0", "-r", "-c", "IOAccelerator"},
	}
	if !isEphemeralTelemetryProbePlatform(rootPID, rootPID, ioreg, nil) {
		t.Fatal("exact ioreg telemetry probe must be treated as ephemeral")
	}
	for name, tc := range map[string]struct {
		parent   int
		snap     LiveProcessSnapshot
		children map[int]struct{}
	}{
		"grandchild":   {rootPID, ioreg, map[int]struct{}{4400: {}}},
		"other parent": {rootPID + 1, ioreg, nil},
		"extra argument": {rootPID, LiveProcessSnapshot{
			Executable: "/usr/sbin/ioreg", Argv: []string{"ioreg", "-l", "-w0", "-r", "-c", "IOAccelerator", "-d", "1"},
		}, nil},
		"other executable": {rootPID, LiveProcessSnapshot{
			Executable: "/usr/bin/ioreg", Argv: ioreg.Argv,
		}, nil},
	} {
		if isEphemeralTelemetryProbePlatform(tc.parent, rootPID, tc.snap, tc.children) {
			t.Errorf("%s: must not be treated as an ephemeral telemetry probe", name)
		}
	}
}
