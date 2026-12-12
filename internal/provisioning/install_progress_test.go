package provisioning

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

func feedAll(p *InstallerProgress, lines ...string) []InstallerUpdate {
	out := make([]InstallerUpdate, len(lines))
	for i, l := range lines {
		out[i] = p.Feed(l)
	}
	return out
}

func TestInstallerProgressUVSequence(t *testing.T) {
	p := &InstallerProgress{}
	ups := feedAll(p,
		"Using CPython 3.12.4",
		"Resolved 4 packages in 812ms",
		"Downloading torch (846.0MiB)",
		" Downloaded torch",
		" Downloaded numpy",
		"Prepared 4 packages in 12.31s",
		"Installed 4 packages in 98ms",
		" + numpy==2.1.0",
	)
	if ups[0].Kind != InstallerLineGeneric || ups[0].Percent != nil || ups[0].Detail != "Using CPython 3.12.4" {
		t.Fatalf("pre-resolve line = %+v, want generic detail with nil percent", ups[0])
	}
	want := []float64{5, 5, 5 + 65.0/4, 5 + 65.0/2, 70, 100, 100}
	for i, w := range want {
		u := ups[i+1]
		if u.Kind != InstallerLineProgress || u.Percent == nil {
			t.Fatalf("line %d = %+v, want progress with percent", i+1, u)
		}
		if diff := *u.Percent - w; diff > 1e-9 || diff < -1e-9 {
			t.Fatalf("line %d percent = %v, want %v", i+1, *u.Percent, w)
		}
	}
	if !strings.HasSuffix(ups[4].Detail, "(2/4)") {
		t.Fatalf("downloaded detail = %q, want n/N suffix", ups[4].Detail)
	}
}

func TestInstallerProgressPipUnknownTotalStaysNil(t *testing.T) {
	p := &InstallerProgress{}
	ups := feedAll(p,
		"Collecting fastapi==0.115.0",
		"  Downloading fastapi-0.115.0-py3-none-any.whl (94 kB)",
		"Requirement already satisfied: anyio in ./venv/lib/python3.12/site-packages",
		"Installing collected packages: starlette, pydantic, fastapi",
		"Successfully installed fastapi-0.115.0 pydantic-2.9 starlette-0.38",
	)
	for i := 0; i < 3; i++ {
		if ups[i].Percent != nil || ups[i].Detail == "" {
			t.Fatalf("line %d = %+v, want nil percent with detail before pip knows N", i, ups[i])
		}
	}
	if !strings.HasSuffix(ups[2].Detail, "(2)") {
		t.Fatalf("collected detail = %q, want running count", ups[2].Detail)
	}
	if ups[3].Percent == nil || *ups[3].Percent != 80 || ups[3].Detail != "Installing 3 packages" {
		t.Fatalf("installing line = %+v, want 80%% and package count", ups[3])
	}
	if ups[4].Percent == nil || *ups[4].Percent != 100 {
		t.Fatalf("success line = %+v, want 100%%", ups[4])
	}
}

func TestInstallerProgressSanitizesAndIgnoresNoise(t *testing.T) {
	p := &InstallerProgress{}
	if u := p.Feed("  ----  "); u.Kind != InstallerLineIgnored {
		t.Fatalf("punctuation line = %+v, want ignored", u)
	}
	u := p.Feed("\x1b[31mLooking in indexes: https://user:secret@pypi.example/simple\x1b[0m")
	if u.Kind != InstallerLineGeneric || strings.Contains(u.Detail, "secret") || strings.Contains(u.Detail, "\x1b") {
		t.Fatalf("sanitized detail = %q", u.Detail)
	}
}

func TestInstallerProgressMonotonicWithinRun(t *testing.T) {
	p := &InstallerProgress{}
	feedAll(p, "Resolved 2 packages in 1s", "Prepared 2 packages in 1s")
	u := p.Feed(" Downloaded late-pkg")
	if u.Percent == nil || *u.Percent < 70 {
		t.Fatalf("late download line regressed: %+v", u)
	}
}

func TestLineSplitWriterSplitsCRLFAndFlushes(t *testing.T) {
	var mu sync.Mutex
	var got []string
	ws := NewLineSplitWriters(2, func(s string) { mu.Lock(); got = append(got, s); mu.Unlock() })
	_, _ = ws[0].Write([]byte("Resolved 3 pack"))
	_, _ = ws[1].Write([]byte("err line\r\n"))
	_, _ = ws[0].Write([]byte("ages in 1s\nprogress\rtail"))
	ws[0].Flush()
	ws[1].Flush()
	want := []string{"err line", "Resolved 3 packages in 1s", "progress", "tail"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func TestSetupLineParserEmitsInstallerProgress(t *testing.T) {
	var events []TransferProgress
	em := NewProgressEmitter(nil, func(ev TransferProgress) { events = append(events, ev) })
	stage, step := "setup_engine", 3
	cur := &step
	// Throttled lines must still advance parser state.
	for _, l := range []string{"Resolved 10 packages in 1s", "Prepared 10 packages in 1s"} {
		stage, cur = ParsePolystrataSetupLine(l, stage, cur, em)
	}
	em.SetMinInterval(0)
	stage, cur = ParsePolystrataSetupLine("Using Python 3.12", stage, cur, em)
	stage, cur = ParsePolystrataSetupLine("Installed 10 packages in 1s", stage, cur, em)
	if stage != "setup_engine" || cur == nil || *cur != 3 || len(events) != 3 {
		t.Fatalf("stage=%s step=%v events=%d, want setup_engine/3 with one throttled", stage, cur, len(events))
	}
	if events[1].Percent != nil || events[1].Detail != "Using Python 3.12" {
		t.Fatalf("generic line = %+v, want nil percent", events[1])
	}
	if last := events[2]; *last.StepTotal != 4 || last.Percent == nil || *last.Percent != 100 {
		t.Fatalf("last event = %+v", last)
	}
	before := len(events)
	ParsePolystrataSetupLine("Resolved 3 packages in 1s", "downloading_model", cur, em)
	if len(events) != before {
		t.Fatal("installer parsing must only apply during setup_engine")
	}
}

func TestAttachInstallerOutputStreamsToContextEmitter(t *testing.T) {
	var events []TransferProgress
	em := NewProgressEmitter(nil, func(ev TransferProgress) { events = append(events, ev) })
	em.SetMinInterval(0)
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcessInstallerOutput$")
	cmd.Env = append(os.Environ(), "INFERYARD_HELPER_INSTALLER_OUTPUT=1")
	var out, errBuf bytes.Buffer
	flush := attachInstallerOutput(WithInstallerEmitter(context.Background(), em), cmd, &out, &errBuf)
	if err := cmd.Run(); err != nil {
		t.Fatalf("helper: %v", err)
	}
	flush()
	if len(events) != 2 || *events[1].Percent != 100 || errBuf.Len() == 0 {
		t.Fatalf("events = %+v stderr = %q", events, errBuf.String())
	}
	plain := exec.Command(os.Args[0], "-test.run=^$")
	attachInstallerOutput(context.Background(), plain, &out, &errBuf)()
	if plain.Stdout != &out {
		t.Fatal("without context emitter stdout must stay the plain buffer")
	}
}

func TestHelperProcessInstallerOutput(t *testing.T) {
	if os.Getenv("INFERYARD_HELPER_INSTALLER_OUTPUT") != "1" {
		return
	}
	fmt.Fprint(os.Stderr, "Resolved 2 packages in 1ms\n")
	fmt.Fprint(os.Stderr, "Installed 2 packages in 1ms")
	os.Exit(0)
}
