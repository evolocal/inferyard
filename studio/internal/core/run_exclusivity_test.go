package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProbePortUsingRunnerCapturesExternalDetails(t *testing.T) {
	selfPID := os.Getpid()
	serverPID := selfPID + 100
	extPID := selfPID + 200
	unrelatedSourcePID := selfPID + 300
	unrelatedRemotePID := selfPID + 400
	raw := fmt.Sprintf(
		"p%d\ncinferyard-studio\nf10\nn127.0.0.1:54321->127.0.0.1:62009\n"+
			"p%d\ncllama-server\nf11\nn127.0.0.1:62009->127.0.0.1:54321\n"+
			"p%d\nccurl\nf12\nn127.0.0.1:55555->127.0.0.1:62009\n"+
			"p%d\ncnowledge-mem\nf13\nn127.0.0.1:62009->127.0.0.1:7897\n"+
			"p%d\ncUniversalControl\nf14\nn[fe80::1%%awdl0]:64798->[fe80::2%%awdl0]:62009\n",
		selfPID, serverPID, extPID, unrelatedSourcePID, unrelatedRemotePID,
	)

	origDesc := descendantPIDsFunc
	descendantPIDsFunc = func(int) []int { return nil }
	t.Cleanup(func() { descendantPIDsFunc = origDesc })

	got := probePortUsingRunner(context.Background(), 62009, []int{serverPID}, func(context.Context, int) ([]byte, []byte, int, error) {
		return []byte(raw), nil, 0, nil
	})
	if got.Status != ExclusivityExternal || got.Port != 62009 || got.SelfPID != selfPID || got.DetectedAt == "" {
		t.Fatalf("unexpected probe header: %+v", got)
	}
	if !slices.Contains(got.ExcludePIDs, selfPID) || !slices.Contains(got.ExcludePIDs, serverPID) {
		t.Fatalf("expected self and server pids in ExcludePIDs, got %v", got.ExcludePIDs)
	}
	if len(got.Clients) != 1 || got.Clients[0] != fmt.Sprintf("curl (PID %d)", extPID) {
		t.Fatalf("expected only real local client, got %v", got.Clients)
	}
	if len(got.Connections) != 3 {
		t.Fatalf("expected 3 matched connections (excluding unrelated noise), got %+v", got.Connections)
	}
	if got.Connections[0].Excluded || !got.Connections[1].Excluded || !got.Connections[2].Excluded {
		t.Fatalf("expected triggering external detail first followed by excluded context: %+v", got.Connections)
	}
	if got.Connections[0].Command != "curl" || got.Connections[0].Address != "127.0.0.1:55555->127.0.0.1:62009" {
		t.Fatalf("unexpected external connection detail: %+v", got.Connections[0])
	}

	// Exclusive path must not attach external details.
	exclRaw := fmt.Sprintf("p%d\ncllama-server\nf11\nn127.0.0.1:62009->127.0.0.1:54321\n", serverPID)
	excl := probePortUsingRunner(context.Background(), 62009, []int{serverPID}, func(context.Context, int) ([]byte, []byte, int, error) {
		return []byte(exclRaw), nil, 0, nil
	})
	if excl.Status != ExclusivityExclusive || len(excl.Connections) != 0 || len(excl.ExcludePIDs) != 0 {
		t.Fatalf("exclusive probe should omit external details, got %+v", excl)
	}
}

func TestProbePortIgnoresUnrelatedPortCollisionsAndDetectsRealClients(t *testing.T) {
	selfPID := os.Getpid()
	serverPID := selfPID + 100
	other1 := selfPID + 201
	other2 := selfPID + 202
	other3 := selfPID + 203

	origDesc := descendantPIDsFunc
	descendantPIDsFunc = func(int) []int {
		t.Fatal("descendant PID scan must not run when only unrelated port collisions exist")
		return nil
	}
	t.Cleanup(func() { descendantPIDsFunc = origDesc })

	// All of these share port 60306 but none connect to the local engine server on port 60306.
	collisionRaw := fmt.Sprintf(
		"p%d\ncinferyard-studio\nf10\nn127.0.0.1:54321->127.0.0.1:60306\n"+
			"p%d\ncinferyard-studio\nf11\nn198.18.0.1:60306->198.18.0.50:443\n"+
			"p%d\ncinferyard-studio\nf12\nn192.168.1.10:48860->192.168.1.125:60306\n"+
			"p%d\ncllama-server\nf13\nn127.0.0.1:60306->127.0.0.1:54321\n"+
			"p%d\ncllama-server\nf14\nn127.0.0.1:60306->0.0.0.0:0\n"+
			"p%d\ncllama-server\nf15\nn127.0.0.1:60306->*:*\n"+
			"p%d\ncnowledge-mem\nf20\nn127.0.0.1:60306->127.0.0.1:7897\n"+
			"p%d\ncUURemote\nf21\nn198.18.0.1:60306->198.18.0.67:443\n"+
			"p%d\ncUniversalControl\nf22\nn[fe80::201b:cdff:fedd:fd5d%%awdl0]:64798->[fe80::70b5:c4ff:fefb:f807%%awdl0]:60306\n"+
			"p%d\ncipv6-srv\nf23\nn[::1]:60306->[::1]:55111\n"+
			"p%d\ncipv6-cli\nf24\nn[::1]:55111->[::1]:60306\n",
		selfPID, selfPID, selfPID, serverPID, serverPID, serverPID, other1, other2, other3, other1+10, other2+10,
	)
	got := probePortUsingRunner(context.Background(), 60306, []int{serverPID}, func(context.Context, int) ([]byte, []byte, int, error) {
		return []byte(collisionRaw), nil, 0, nil
	})
	if got.Status != ExclusivityExclusive {
		t.Fatalf("expected unrelated port collisions (including separate IPv6 service) to stay exclusive, got %+v", got)
	}

	// Real IPv6 loopback client must still be caught when server has no sockets visible (fallback)
	// and when a dual-stack engine actually accepted the IPv6 connection.
	descendantPIDsFunc = func(int) []int { return nil }
	ipv6Raw := fmt.Sprintf("p%d\ncbrowser\nf30\nn[::1]:55111->[::1]:60306\n", other1)
	ipv6 := probePortUsingRunner(context.Background(), 60306, []int{serverPID}, func(context.Context, int) ([]byte, []byte, int, error) {
		return []byte(ipv6Raw), nil, 0, nil
	})
	if ipv6.Status != ExclusivityExternal || len(ipv6.Clients) != 1 || ipv6.Clients[0] != fmt.Sprintf("browser (PID %d)", other1) {
		t.Fatalf("expected IPv6 loopback client detected in fallback mode, got %+v", ipv6)
	}
	dualStackRaw := fmt.Sprintf(
		"p%d\ncllama-server\nf13\nn127.0.0.1:60306->127.0.0.1:54321\nn[::1]:60306->[::1]:55111\n"+
			"p%d\ncbrowser\nf30\nn[::1]:55111->[::1]:60306\n",
		serverPID, other1,
	)
	dualStack := probePortUsingRunner(context.Background(), 60306, []int{serverPID}, func(context.Context, int) ([]byte, []byte, int, error) {
		return []byte(dualStackRaw), nil, 0, nil
	})
	if dualStack.Status != ExclusivityExternal || len(dualStack.Clients) != 1 || dualStack.Clients[0] != fmt.Sprintf("browser (PID %d)", other1) {
		t.Fatalf("expected IPv6 client on dual-stack engine detected, got %+v", dualStack)
	}

	// Real LAN peer hitting the engine server on localPort == 60306 must still be caught.
	lanRaw := fmt.Sprintf("p%d\ncllama-server\nf13\nn192.168.1.10:60306->192.168.1.42:51001\n", serverPID)
	lan := probePortUsingRunner(context.Background(), 60306, []int{serverPID}, func(context.Context, int) ([]byte, []byte, int, error) {
		return []byte(lanRaw), nil, 0, nil
	})
	if lan.Status != ExclusivityExternal || len(lan.Clients) != 1 || lan.Clients[0] != "LAN (192.168.1.42)" {
		t.Fatalf("expected real LAN client detected, got %+v", lan)
	}
}

func TestClassifyLsofEstablishedCapsDetails(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxExclusivityDetailConns+10; i++ {
		fmt.Fprintf(&b, "p%d\ncclient-%d\nn127.0.0.1:%d->127.0.0.1:62009\n", 200+i, i, 50000+i)
	}
	clients, details, hasUnexcluded := classifyLsofEstablished(parseLsofEstablishedSockets([]byte(b.String())), 62009, map[int]bool{}, map[int]bool{})
	if !hasUnexcluded || len(clients) != maxExclusivityDetailConns+10 || len(details) != maxExclusivityDetailConns {
		t.Fatalf("expected details capped at %d with all clients counted, got clients=%d details=%d unexcluded=%v",
			maxExclusivityDetailConns, len(clients), len(details), hasUnexcluded)
	}

	// Triggering external connections must not be evicted by >32 excluded benchmark sockets.
	var mixed strings.Builder
	for i := 0; i < maxExclusivityDetailConns+4; i++ {
		fmt.Fprintf(&mixed, "p100\ncllama-server\nn127.0.0.1:62009->127.0.0.1:%d\n", 40000+i)
	}
	fmt.Fprintf(&mixed, "p9000\nccurl\nn127.0.0.1:59999->127.0.0.1:62009\n")
	mClients, mDetails, mUnexcl := classifyLsofEstablished(
		parseLsofEstablishedSockets([]byte(mixed.String())), 62009, map[int]bool{100: true}, map[int]bool{100: true},
	)
	if !mUnexcl || len(mClients) != 1 || mClients[0] != "curl (PID 9000)" || len(mDetails) != maxExclusivityDetailConns {
		t.Fatalf("unexpected mixed cap result: clients=%v details=%d unexcl=%v", mClients, len(mDetails), mUnexcl)
	}
	if mDetails[0].Excluded || mDetails[0].PID != 9000 || mDetails[0].Address != "127.0.0.1:59999->127.0.0.1:62009" {
		t.Fatalf("expected triggering external row preserved at index 0, got %+v", mDetails[0])
	}
}

func TestRunExclusivityTrackerPersistsAndPreservesDetails(t *testing.T) {
	s := testService(t)
	ws := t.TempDir()
	s.mu.Lock()
	s.settings.WorkspaceRoot = &ws
	s.mu.Unlock()

	origProbe := probePortFunc
	t.Cleanup(func() { probePortFunc = origProbe })

	probePortFunc = func(_ context.Context, port int, exclude []int) ExternalConnProbe {
		return ExternalConnProbe{
			Status:      ExclusivityExternal,
			Clients:     []string{"mystery (PID 4242)"},
			Count:       1,
			Port:        port,
			SelfPID:     os.Getpid(),
			ExcludePIDs: append([]int{os.Getpid()}, exclude...),
			Connections: []ExternalConnDetail{
				{PID: 4242, Command: "mystery", Address: "127.0.0.1:55555->127.0.0.1:62009"},
			},
		}
	}

	runID := "20261213T130000Z-probe"
	entry := &runEntry{
		Task:          RunTask{RunId: ptr(runID)},
		probeEndpoint: "http://127.0.0.1:62009",
		probePID:      9001,
	}
	tr := s.startRunExclusivity(context.Background(), entry)
	tr.finish(entry)

	initID := "20261213T130100Z-initial"
	initProbe := ExternalConnProbe{
		Status:      ExclusivityExternal,
		DetectedAt:  "2026-12-13T13:00:55Z",
		Clients:     []string{"python3 (PID 7777)"},
		Count:       1,
		Port:        62010,
		SelfPID:     os.Getpid(),
		ExcludePIDs: []int{os.Getpid(), 9002},
		Connections: []ExternalConnDetail{
			{PID: 7777, Command: "python3", Address: "127.0.0.1:56666->127.0.0.1:62010"},
		},
	}
	initEntry := &runEntry{
		Task:               RunTask{RunId: ptr(initID)},
		initialExclusivity: ExclusivityExternal,
		initialEvidence:    InitialExclusivityEvidenceFromProbe(initProbe),
		probeEndpoint:      "http://127.0.0.1:62010",
		probePID:           9002,
	}
	s.startRunExclusivity(context.Background(), initEntry).finish(initEntry)

	initMinimalID := "20261213T130130Z-initial-minimal"
	initMinimalEntry := &runEntry{
		Task:               RunTask{RunId: ptr(initMinimalID)},
		initialExclusivity: ExclusivityExternal,
		probeEndpoint:      "http://127.0.0.1:62011",
		probePID:           9003,
	}
	s.startRunExclusivity(context.Background(), initMinimalEntry).finish(initMinimalEntry)

	initMismatchID := "20261213T130145Z-initial-mismatch"
	initMismatchEntry := &runEntry{
		Task:               RunTask{RunId: ptr(initMismatchID)},
		initialExclusivity: ExclusivityExternal,
		initialEvidence:    InitialExclusivityEvidenceFromProbe(initProbe),
		probeEndpoint:      "http://127.0.0.1:48861",
		probePID:           9004,
	}
	s.startRunExclusivity(context.Background(), initMismatchEntry).finish(initMismatchEntry)

	s.recordRunExclusivity("20261213T130200Z-exclusive", ExclusivityExclusive)
	s.recordReportExclusivity("report-test", []string{runID, "20261213T130200Z-exclusive"})

	raw, err := os.ReadFile(filepath.Join(ws, exclusivitySidecarName))
	must(t, err)
	var store exclusivityStore
	must(t, json.Unmarshal(raw, &store))

	if store.Runs[runID] != ExclusivityExternal || store.Reports["report-test"] != ExclusivityExternal {
		t.Fatalf("unexpected status map: runs=%v reports=%v", store.Runs, store.Reports)
	}
	ev, ok := store.Details[runID]
	if !ok {
		t.Fatalf("missing details for %s in %s", runID, string(raw))
	}
	if ev.Source != "probe" || ev.Port != 62009 || ev.DetectedAt == "" || len(ev.Clients) != 1 || ev.Clients[0] != "mystery (PID 4242)" {
		t.Fatalf("unexpected probe evidence: %+v", ev)
	}
	if len(ev.Connections) != 1 || ev.Connections[0].Address != "127.0.0.1:55555->127.0.0.1:62009" {
		t.Fatalf("unexpected probe evidence connections: %+v", ev.Connections)
	}
	initEv, ok := store.Details[initID]
	if !ok || initEv.Source != "initial" || initEv.Port != 62010 || initEv.DetectedAt != "2026-12-13T13:00:55Z" ||
		len(initEv.Clients) != 1 || initEv.Clients[0] != "python3 (PID 7777)" ||
		len(initEv.Connections) != 1 || initEv.Connections[0].PID != 7777 {
		t.Fatalf("unexpected initial evidence with precheck probe: ok=%v ev=%+v", ok, initEv)
	}
	minEv, ok := store.Details[initMinimalID]
	if !ok || minEv.Source != "initial" || minEv.Port != 62011 || minEv.DetectedAt == "" || len(minEv.Clients) != 0 || len(minEv.Connections) != 0 {
		t.Fatalf("unexpected minimal initial evidence: ok=%v ev=%+v", ok, minEv)
	}
	misEv, ok := store.Details[initMismatchID]
	if !ok || misEv.Source != "initial" || misEv.Port != 48861 || len(misEv.Clients) != 0 || len(misEv.Connections) != 0 {
		t.Fatalf("mismatched port initial evidence must not cross-attribute foreign service details: ok=%v ev=%+v", ok, misEv)
	}
	if _, hasExcl := store.Details["20261213T130200Z-exclusive"]; hasExcl {
		t.Fatalf("exclusive run should not store details: %+v", store.Details)
	}
}
