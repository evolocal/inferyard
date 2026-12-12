package provisioning

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// InstallerLineKind classifies one uv / pip output line.
type InstallerLineKind int

const (
	// InstallerLineIgnored is blank or punctuation-only output.
	InstallerLineIgnored InstallerLineKind = iota
	// InstallerLineGeneric is a meaningful line without installer progress semantics.
	InstallerLineGeneric
	// InstallerLineProgress is a recognised uv / pip progress milestone.
	InstallerLineProgress
)

// InstallerUpdate is the in-phase progress derived from one installer output line.
type InstallerUpdate struct {
	Kind    InstallerLineKind
	Percent *float64 // in-phase 0-100; nil while the package count is unknown
	Detail  string   // sanitized latest meaningful line
}

// InstallerProgress turns uv / pip install output into a monotonic in-phase fraction.
// uv reports the package count up front ("Resolved N packages"); pip only after
// resolution ("Installing collected packages: ..."), so pip stays nil until then.
type InstallerProgress struct {
	total, downloaded, installed, collected int
	fraction                                float64
	known, finished                         bool
}

var (
	instResolvedRE   = regexp.MustCompile(`^Resolved (\d+) packages?\b`)
	instPreparedRE   = regexp.MustCompile(`^Prepared (\d+) packages?\b`)
	instInstalledRE  = regexp.MustCompile(`^(?:Installed|Audited) (\d+) packages?\b`)
	instDownloadedRE = regexp.MustCompile(`^Downloaded (\S+)`)
	instPlusRE       = regexp.MustCompile(`^\+ (\S+)`)
	instCollectRE    = regexp.MustCompile(`^(?:Collecting|Requirement already satisfied:) (\S+)`)
	instPipInstallRE = regexp.MustCompile(`^Installing collected packages: (.+)$`)
	instPipDoneRE    = regexp.MustCompile(`^Successfully installed\b`)
	instDownloadRE   = regexp.MustCompile(`^(?:Downloading|Building wheel for|Using cached) \S+`)
)

const (
	instResolvedFrac   = 0.05
	instPreparedFrac   = 0.70
	instPipInstallFrac = 0.80
)

func (p *InstallerProgress) raise(f float64) {
	p.known = true
	p.fraction = max(p.fraction, min(1, f))
}

func (p *InstallerProgress) resetIfFinished() {
	if p.finished {
		*p = InstallerProgress{}
	}
}

func (p *InstallerProgress) countSuffix(n int) string {
	if p.total <= 0 {
		return ""
	}
	return fmt.Sprintf(" (%d/%d)", min(n, p.total), p.total)
}

// Feed parses one raw output line and returns the resulting in-phase progress.
func (p *InstallerProgress) Feed(raw string) InstallerUpdate {
	line := strings.TrimSpace(SanitizePolystrataLogLine(raw))
	if !strings.ContainsFunc(line, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return InstallerUpdate{Kind: InstallerLineIgnored}
	}
	detail, ok := p.feedUV(line)
	if !ok {
		detail, ok = p.feedPip(line)
	}
	kind := InstallerLineProgress
	if !ok {
		kind, detail = InstallerLineGeneric, line
	}
	upd := InstallerUpdate{Kind: kind, Detail: SanitizeDetail(detail, defaultDetailMaxChars)}
	if p.known {
		v := p.fraction * 100
		upd.Percent = &v
	}
	return upd
}

// feedUV handles uv milestones (also the shared "Downloaded" / " + pkg" lines).
func (p *InstallerProgress) feedUV(line string) (string, bool) {
	switch {
	case instResolvedRE.MatchString(line):
		p.resetIfFinished()
		p.total, _ = strconv.Atoi(instResolvedRE.FindStringSubmatch(line)[1])
		p.raise(instResolvedFrac)
	case instPreparedRE.MatchString(line):
		p.raise(instPreparedFrac)
	case instInstalledRE.MatchString(line):
		p.raise(1)
		p.finished = true
	case instDownloadedRE.MatchString(line):
		p.downloaded++
		p.raiseCounted(instResolvedFrac, instPreparedFrac, p.downloaded)
		return line + p.countSuffix(p.downloaded), true
	case instPlusRE.MatchString(line):
		p.installed++
		p.raiseCounted(instPreparedFrac, 1, p.installed)
		return line + p.countSuffix(p.installed), true
	default:
		return "", false
	}
	return line, true
}

// feedPip handles pip milestones; pip only reveals the package count after resolution.
func (p *InstallerProgress) feedPip(line string) (string, bool) {
	switch {
	case instPipDoneRE.MatchString(line):
		p.raise(1)
		p.finished = true
	case instPipInstallRE.MatchString(line):
		p.total = len(strings.Split(instPipInstallRE.FindStringSubmatch(line)[1], ","))
		p.raise(instPipInstallFrac)
		return fmt.Sprintf("Installing %d packages", p.total), true
	case instCollectRE.MatchString(line):
		p.resetIfFinished()
		p.collected++
		return fmt.Sprintf("%s (%d)", line, p.collected), true
	case instDownloadRE.MatchString(line):
	default:
		return "", false
	}
	return line, true
}

func (p *InstallerProgress) raiseCounted(from, to float64, n int) {
	if p.total > 0 {
		p.raise(from + (to-from)*float64(n)/float64(p.total))
	}
}

// LineSplitWriter forwards complete \r / \n terminated lines to fn; safe for concurrent writers.
type LineSplitWriter struct {
	mu  *sync.Mutex
	buf []byte
	fn  func(string)
}

// NewLineSplitWriters returns n writers sharing one lock so fn is never called concurrently.
func NewLineSplitWriters(n int, fn func(string)) []*LineSplitWriter {
	mu := &sync.Mutex{}
	out := make([]*LineSplitWriter, n)
	for i := range out {
		out[i] = &LineSplitWriter{mu: mu, fn: fn}
	}
	return out
}

const maxPendingLineBytes = 64 * 1024

func (w *LineSplitWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexAny(w.buf, "\r\n")
		if i < 0 {
			break
		}
		if i > 0 {
			w.fn(string(w.buf[:i]))
		}
		w.buf = w.buf[i+1:]
	}
	if len(w.buf) > maxPendingLineBytes {
		w.fn(string(w.buf))
		w.buf = w.buf[:0]
	}
	return len(p), nil
}

// Flush forwards any trailing unterminated line.
func (w *LineSplitWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.fn(string(w.buf))
		w.buf = w.buf[:0]
	}
}

var _ io.Writer = (*LineSplitWriter)(nil)

type installerEmitterCtxKey struct{}

// WithInstallerEmitter lets venv / pip subprocesses stream their output to emitter as setup_engine progress.
func WithInstallerEmitter(ctx context.Context, emitter *ProgressEmitter) context.Context {
	if emitter == nil {
		return ctx
	}
	return context.WithValue(ctx, installerEmitterCtxKey{}, emitter)
}

// attachInstallerOutput tees cmd output into the context emitter (if any) and returns a flush func.
func attachInstallerOutput(ctx context.Context, cmd *exec.Cmd, stdout, stderr io.Writer) func() {
	cmd.Stdout, cmd.Stderr = stdout, stderr
	emitter, _ := ctx.Value(installerEmitterCtxKey{}).(*ProgressEmitter)
	if emitter == nil {
		return func() {}
	}
	step, stepTotal := 3, 4
	split := NewLineSplitWriters(2, func(line string) {
		if u := emitter.feedInstaller(line); u.Kind != InstallerLineIgnored {
			emitter.Emit("setup_engine", 0, nil, &step, &stepTotal, u.Percent, u.Detail, u.Percent != nil && *u.Percent >= 100)
		}
	})
	cmd.Stdout, cmd.Stderr = io.MultiWriter(stdout, split[0]), io.MultiWriter(stderr, split[1])
	return func() {
		split[0].Flush()
		split[1].Flush()
	}
}
