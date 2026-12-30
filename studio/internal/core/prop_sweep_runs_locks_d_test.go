package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"inferyard/internal/store"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/inferyard"

	"pgregory.net/rapid"
)

func TestPropLocalNonLANVLLMEnvDefaultsLoopback(t *testing.T) {
	families := []string{"vllm", "llama-cpp", "mlx-lm", "omlx"}

	rapid.Check(t, func(rt *rapid.T) {
		family := rapid.SampledFrom(families).Draw(rt, "family")
		lanAccess := rapid.Bool().Draw(rt, "lanAccess")
		overrideMode := rapid.SampledFrom([]string{"none", "empty", "explicit"}).Draw(rt, "overrideMode")
		overrides := map[string]string{"SAFE_VAR": "1"}
		switch overrideMode {
		case "empty":
			overrides["VLLM_HOST_IP"] = "   "
		case "explicit":
			overrides["VLLM_HOST_IP"] = "10.1.2.3"
		}

		cmd := exec.Command("true")
		startup := Startup{
			Local:       true,
			Family:      family,
			LANAccess:   lanAccess,
			Environment: overrides,
		}
		if err := configureEngineProcess(cmd, startup); err != nil {
			rt.Fatalf("configureEngineProcess failed: %v", err)
		}

		sanitized := supervisor.SanitizeProcessEnv(supervisor.EnvOptions{
			Overrides: overrides, Family: family, LANAccess: lanAccess, ApplyFastStart: true,
		})
		lookup := func(env []string, key string) (string, bool) {
			for i := len(env) - 1; i >= 0; i-- {
				if k, v, ok := strings.Cut(env[i], "="); ok && k == key {
					return v, true
				}
			}
			return "", false
		}
		gotIP, hasIP := lookup(cmd.Env, "VLLM_HOST_IP")
		sanIP, sanHas := lookup(sanitized, "VLLM_HOST_IP")
		if gotIP != sanIP || hasIP != sanHas {
			rt.Fatalf("configureEngineProcess env (%q,%v) != SanitizeProcessEnv (%q,%v)", gotIP, hasIP, sanIP, sanHas)
		}

		switch {
		case overrideMode == "explicit":
			if !hasIP || gotIP != "10.1.2.3" {
				rt.Fatalf("explicit VLLM_HOST_IP override clobbered: got (%q, %v)", gotIP, hasIP)
			}
		case family == "vllm" && !lanAccess:
			if !hasIP || gotIP != "127.0.0.1" {
				rt.Fatalf("local non-LAN vLLM missing 127.0.0.1 VLLM_HOST_IP default: got (%q, %v)", gotIP, hasIP)
			}
		default:
			if hasIP && gotIP == "127.0.0.1" && os.Getenv("VLLM_HOST_IP") != "127.0.0.1" {
				rt.Fatalf("non-vLLM or LAN launch unexpectedly injected VLLM_HOST_IP=127.0.0.1 (family=%s lan=%v)", family, lanAccess)
			}
		}
	})
}

func TestPropCanonicalBundleNameAndReadConfigWithEndpoint(t *testing.T) {
	aliases := map[string]string{
		"zh-core-v3":        inferyard.DefaultBundleCore,
		"zh-svg-pelican-v1": inferyard.DefaultBundlePelican,
		"zh-os-ops-v1":      inferyard.DefaultBundleOSOps,
	}

	rapid.Check(t, func(rt *rapid.T) {
		rawID := rapid.SampledFrom([]string{
			"zh-core-v3", "zh-svg-pelican-v1", "zh-os-ops-v1",
			inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps,
			"custom-" + rapid.StringMatching(`[a-z0-9-]{2,8}`).Draw(rt, "custom"),
		}).Draw(rt, "rawID")

		c1 := inferyard.CanonicalBundleName(rawID)
		c2 := inferyard.CanonicalBundleName(c1)
		if c1 != c2 {
			rt.Fatalf("CanonicalBundleName not idempotent: %q -> %q -> %q", rawID, c1, c2)
		}
		if want, isAlias := aliases[rawID]; isAlias && c1 != want {
			rt.Fatalf("CanonicalBundleName(%q) = %q, want %q", rawID, c1, want)
		}

		if _, _, _, _, _, err := readConfigWithEndpoint("relative/config.toml"); err == nil {
			rt.Fatalf("readConfigWithEndpoint accepted relative path")
		}

		root := t.TempDir()
		cfgDir := filepath.Join(root, "bound")
		propSRLMkdir(t, cfgDir)

		pid := rapid.SampledFrom([]int64{-1, 0, 1234}).Draw(rt, "pid")
		ticks := rapid.SampledFrom([]int64{-5, 0, 56789}).Draw(rt, "ticks")
		emptyBundleID := rapid.Bool().Draw(rt, "emptyBundleID")
		noJSONSuffix := rapid.Bool().Draw(rt, "noJSONSuffix")
		relPaths := rapid.Bool().Draw(rt, "relPaths")

		bundleFile := "frozen-bundle.json"
		if noJSONSuffix {
			bundleFile = "frozenbundle"
		}
		bundlePath := filepath.Join(cfgDir, bundleFile)
		bid := rawID
		if emptyBundleID {
			bid = ""
		}
		propSRLWriteJSON(t, bundlePath, map[string]any{"bundle_id": bid})

		outField := filepath.Join(root, "results")
		bundleField := bundlePath
		if relPaths {
			outField = "../results"
			bundleField = bundleFile
		}
		cfgPath := filepath.Join(cfgDir, "config.toml")
		tomlContent := fmt.Sprintf("[output]\nroot = %q\n[bundle]\npath = %q\n[endpoint]\nserver_pid = %d\nprocess_start_ticks = %d\n",
			outField, bundleField, pid, ticks)
		mustWriteFile(t, cfgPath, []byte(tomlContent), 0o600)

		_, gotRoot, gotBundle, gotPID, gotTicks, err := readConfigWithEndpoint(cfgPath)
		wantOK := pid > 0 && ticks > 0 && !emptyBundleID
		if !wantOK {
			if err == nil {
				rt.Fatalf("readConfigWithEndpoint unexpectedly succeeded for pid=%d ticks=%d emptyBid=%v", pid, ticks, emptyBundleID)
			}
			return
		}
		if err != nil {
			rt.Fatalf("readConfigWithEndpoint valid fixture failed: %v", err)
		}
		if gotPID != pid || gotTicks != ticks || !filepath.IsAbs(gotRoot) {
			rt.Fatalf("unexpected parsed config values: root=%q pid=%d ticks=%d", gotRoot, gotPID, gotTicks)
		}
		if noJSONSuffix && gotBundle != c1 {
			rt.Fatalf("no-.json bundle fallback = %q, want CanonicalBundleName(%q)=%q", gotBundle, rawID, c1)
		}
	})
}

func TestPropRunAdmissionRejectsOrphanOrPrimaryStopping(t *testing.T) {
	engStates := []string{"stopping", "running", "stopped", "failed"}

	rapid.Check(t, func(rt *rapid.T) {
		addHigher := rapid.Bool().Draw(rt, "addHigher")
		closing := addHigher && rapid.Bool().Draw(rt, "closing")
		updateApplying := addHigher && rapid.Bool().Draw(rt, "updateApplying")
		deletingAssets := 0
		if addHigher {
			deletingAssets = rapid.IntRange(0, 2).Draw(rt, "deletingAssets")
		}
		sweepActive := addHigher && rapid.Bool().Draw(rt, "sweepActive")
		venvUpgrading := addHigher && rapid.Bool().Draw(rt, "venvUpgrading")
		abActive := addHigher && rapid.Bool().Draw(rt, "abActive")
		hasPrimary := rapid.Bool().Draw(rt, "hasPrimary")
		primaryState := rapid.SampledFrom(engStates).Draw(rt, "primaryState")
		hasOrphan := rapid.Bool().Draw(rt, "hasOrphan")
		orphanState := rapid.SampledFrom(engStates).Draw(rt, "orphanState")

		s := &Service{
			closing:          closing,
			updateApplying:   updateApplying,
			deletingAssets:   deletingAssets,
			services:         map[string]*engineEntry{},
			orphanedServices: map[string]*orphanEngine{},
		}
		if sweepActive {
			s.activeSweep = "sw-1"
			s.activeSweepNode = LocalNodeID
		}
		if venvUpgrading {
			s.downloads = append(s.downloads, &downloadEntry{
				Task: DownloadTask{Kind: "engine_update", State: "downloading"},
			})
		}
		if abActive {
			s.runs = append(s.runs, &runEntry{
				Task: RunTask{State: "running", AgentBench: &AgentBenchTask{}},
			})
		}
		if hasPrimary {
			s.services[primaryEngineServiceKey] = &engineEntry{state: EngineState{State: primaryState}}
		}
		if hasOrphan {
			s.orphanedServices[primaryEngineServiceKey] = &orphanEngine{state: EngineState{State: orphanState}}
		}

		apiErr := s.admitRunLocked()
		higherBlocker := sweepActive || closing || updateApplying || deletingAssets > 0 || venvUpgrading || abActive
		stopping := (hasPrimary && primaryState == "stopping") || (hasOrphan && orphanState == "stopping")

		switch {
		case higherBlocker:
			if apiErr == nil {
				rt.Fatalf("expected higher-priority blocker to reject admitRunLocked")
			}
		case stopping:
			if apiErr == nil || apiErr.Code != "engine_stopping" {
				rt.Fatalf("stopping engine (primary=%v/%s orphan=%v/%s) returned %+v, want engine_stopping",
					hasPrimary, primaryState, hasOrphan, orphanState, apiErr)
			}
		default:
			if apiErr != nil {
				rt.Fatalf("clear state unexpectedly rejected admitRunLocked: %+v", apiErr)
			}
		}

		if sweepActive && !closing && !updateApplying && deletingAssets == 0 && !venvUpgrading && !abActive && !stopping {
			if err2 := s.admitRunForLocked("sw-1"); err2 != nil {
				rt.Fatalf("admitRunForLocked with owning sweepID rejected: %+v", err2)
			}
		}
	})
}

func TestPropEngineOwnerCASPreventsStaleClobber(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	propSRLMkdir(t, ws)
	s := newTestService(t, ws)

	replaceOwner := func(ref engineOwnerRef, expected, next engineOwner) error {
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		var replaced bool
		ran, dErr := s.withWorkspaceDB(ref.workspace, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
			var rErr error
			replaced, rErr = wdb.CompareAndReplaceServiceOwner(ctx, ref.serviceID, matchOwner(expected), store.ServiceOwnerRow{
				ServiceID: ref.serviceID, IsPrimary: ref.isPrimary, OwnerJSON: string(raw),
			})
			return rErr
		})
		if dErr != nil {
			return dErr
		}
		if !ran || !replaced {
			return os.ErrInvalid
		}
		return nil
	}

	rapid.Check(t, func(rt *rapid.T) {
		svcID := "svc-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "svcID")
		ref := serviceOwnerRef(ws, svcID)

		o1 := engineOwner{
			ServiceID: svcID, PID: int64(rapid.IntRange(100, 999).Draw(rt, "p1")),
			StartTicks: int64(rapid.IntRange(1, 999).Draw(rt, "t1")), Endpoint: "http://127.0.0.1:8001",
		}
		o2 := engineOwner{
			ServiceID: svcID, PID: o1.PID + 1, StartTicks: o1.StartTicks + 1, Endpoint: "http://127.0.0.1:8002",
			Workers: []engineProcessIdentity{{PID: o1.PID + 10, StartTicks: o1.StartTicks + 5}},
		}
		o3 := engineOwner{
			ServiceID: svcID, PID: o2.PID + 1, StartTicks: o2.StartTicks + 1, Endpoint: "http://127.0.0.1:8003",
		}

		if err := s.writeEngineOwnerRef(ref, o1); err != nil {
			rt.Fatalf("write o1: %v", err)
		}
		if err := s.writeEngineOwnerRef(ref, o2); err != nil {
			rt.Fatalf("write o2: %v", err)
		}

		if err := replaceOwner(ref, o1, o3); err == nil {
			rt.Fatalf("stale CompareAndReplaceServiceOwner(expected=o1) unexpectedly succeeded")
		}
		_ = s.removeEngineOwnerRef(ref, o1)

		readCurrent := func() (engineOwner, bool) {
			var cur engineOwner
			var found bool
			_, _ = s.withWorkspaceDB(ws, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
				rows, err := wdb.ListServiceOwners(ctx)
				if err != nil {
					return err
				}
				for _, row := range rows {
					if row.ServiceID == svcID {
						if json.Unmarshal([]byte(row.OwnerJSON), &cur) != nil {
							rt.Fatalf("corrupted owner JSON in workspace.db: %s", row.OwnerJSON)
						}
						found = true
						break
					}
				}
				return nil
			})
			return cur, found
		}

		cur, found := readCurrent()
		if !found || !reflect.DeepEqual(cur, o2) {
			rt.Fatalf("stale CAS clobbered o2: found=%v cur=%+v want=%+v", found, cur, o2)
		}

		var wins atomic.Int32
		var wg sync.WaitGroup
		wg.Go(func() {
			if replaceOwner(ref, o2, o3) == nil {
				wins.Add(1)
			}
		})
		wg.Go(func() {
			if replaceOwner(ref, o2, o1) == nil {
				wins.Add(1)
			}
		})
		wg.Wait()
		if w := wins.Load(); w != 1 {
			rt.Fatalf("concurrent CAS winners = %d, want exactly 1", w)
		}
		winner, found := readCurrent()
		if !found || (!reflect.DeepEqual(winner, o3) && !reflect.DeepEqual(winner, o1)) {
			rt.Fatalf("unexpected post-CAS owner: found=%v winner=%+v", found, winner)
		}

		if err := s.removeEngineOwnerRef(ref, winner); err != nil {
			rt.Fatalf("exact removeEngineOwnerRef failed: %v", err)
		}
		if _, stillFound := readCurrent(); stillFound {
			rt.Fatalf("exact removeEngineOwnerRef did not delete owner row")
		}
	})
}

func TestPropStartupSecurityArgsShutdownGateAndBindingAlive(t *testing.T) {
	credFlags := []string{"--api-key", "--API-KEY", "--api-key-file", "--password", "--token", "-hft", "--hf-token"}
	nonLoopbackHosts := []string{"0.0.0.0", "::", "192.168.1.5", "10.0.0.1", "example.com"}
	loopbackHosts := []string{"127.0.0.1", "::1", "localhost"}

	rapid.Check(t, func(rt *rapid.T) {
		prefixArgs := rapid.SliceOfN(rapid.SampledFrom([]string{"--ctx-size", "4096", "--port", "8080", "--threads", "4"}), 0, 4).Draw(rt, "prefixArgs")
		suffixArgs := rapid.SliceOfN(rapid.SampledFrom([]string{"--no-webui", "--metrics"}), 0, 3).Draw(rt, "suffixArgs")
		credKind := rapid.SampledFrom([]string{"clean", "flag_eq", "flag_sep", "sk_token", "url_userinfo"}).Draw(rt, "credKind")

		args := append([]string(nil), prefixArgs...)
		switch credKind {
		case "flag_eq":
			args = append(args, rapid.SampledFrom(credFlags).Draw(rt, "cf")+"=secret123")
		case "flag_sep":
			args = append(args, rapid.SampledFrom(credFlags).Draw(rt, "cf"), "secret123")
		case "sk_token":
			args = append(args, "sk-proj1234567890")
		case "url_userinfo":
			args = append(args, "https://user:pass@example.com/model.gguf")
		}
		args = append(args, suffixArgs...)

		credErr := validateEngineArgsCredentials(args)
		if credKind == "clean" {
			if credErr != nil {
				rt.Fatalf("clean args %v rejected: %+v", args, credErr)
			}
		} else if credErr == nil || credErr.Code != "engine_credentials_forbidden" {
			rt.Fatalf("credential args %v (%s) returned %+v, want engine_credentials_forbidden", args, credKind, credErr)
		}

		lanAccess := rapid.Bool().Draw(rt, "lanAccess")
		firstHost := rapid.SampledFrom(append(slices.Clone(nonLoopbackHosts), loopbackHosts...)).Draw(rt, "firstHost")
		overrideLoopback := rapid.Bool().Draw(rt, "overrideLoopback")
		hostArgs := []string{"--host", firstHost}
		if overrideLoopback {
			hostArgs = append(hostArgs, "--host", "127.0.0.1")
		}
		hostArgs = append(hostArgs, "--port", "8080")

		wantAllowed := isAllowedBindHost(firstHost, lanAccess)
		_, _, hostErr := validateStartup(Startup{Args: hostArgs, LANAccess: lanAccess, Path: "/bin/sh"})
		if wantAllowed {
			if hostErr != nil && hostErr.Code == "engine_host_not_loopback" {
				rt.Fatalf("allowed host %q (lan=%v) rejected as non-loopback: %+v", firstHost, lanAccess, hostErr)
			}
		} else if hostErr == nil || hostErr.Code != "engine_host_not_loopback" {
			rt.Fatalf("disallowed host %q (lan=%v, override=%v) returned %+v, want engine_host_not_loopback",
				firstHost, lanAccess, overrideLoopback, hostErr)
		}

		if credKind != "clean" {
			if _, _, err := validateStartup(Startup{Args: args, Path: "/bin/sh"}); err == nil || err.Code != "engine_credentials_forbidden" {
				rt.Fatalf("validateStartup missed forbidden credentials: %+v", err)
			}
		}
	})

	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	boundDir := filepath.Join(ws, "bound", "b1")
	propSRLMkdir(t, boundDir)
	s := newTestService(t, ws)

	if alive, apiErr := s.BindingAlive("../outside"); alive || apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("BindingAlive escape path = (%v, %+v), want (false, invalid_request)", alive, apiErr)
	}
	badCfg := filepath.Join(boundDir, "bad.toml")
	mustWriteFile(t, badCfg, []byte("[endpoint]\nserver_pid = 0\nprocess_start_ticks = -1\n"), 0o600)
	if alive, apiErr := s.BindingAlive(badCfg); alive || apiErr == nil || apiErr.Code != "cli_error" {
		t.Fatalf("BindingAlive non-positive pid/ticks = (%v, %+v), want (false, cli_error)", alive, apiErr)
	}
	selfPID := int64(os.Getpid())
	if selfTicks, err := proctree.StartTicks(selfPID); err == nil && selfTicks > 0 {
		goodCfg := filepath.Join(boundDir, "config.toml")
		mustWriteFile(t, goodCfg, []byte(fmt.Sprintf("[endpoint]\nserver_pid = %d\nprocess_start_ticks = %d\n", selfPID, selfTicks)), 0o600)
		if alive, apiErr := s.BindingAlive(boundDir); !alive || apiErr != nil {
			t.Fatalf("BindingAlive self matching ticks = (%v, %+v), want (true, nil)", alive, apiErr)
		}
		wrongCfg := filepath.Join(boundDir, "wrong.toml")
		mustWriteFile(t, wrongCfg, []byte(fmt.Sprintf("[endpoint]\nserver_pid = %d\nprocess_start_ticks = %d\n", selfPID, selfTicks+1)), 0o600)
		if alive, apiErr := s.BindingAlive(wrongCfg); alive || apiErr != nil {
			t.Fatalf("BindingAlive self mismatched ticks = (%v, %+v), want (false, nil)", alive, apiErr)
		}
	}

	s.beginShutdown()
	if !s.Closing() {
		t.Fatal("Closing() = false after beginShutdown()")
	}
	s.mu.Lock()
	admitErr := s.admitRunLocked()
	s.mu.Unlock()
	if admitErr == nil || admitErr.Code != "service_closing" {
		t.Fatalf("admitRunLocked after beginShutdown() = %+v, want service_closing", admitErr)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
}
