package provisioning

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	defaultProgressMinInterval = 250 * time.Millisecond
	rateWindowDuration         = 5 * time.Second
	maxRateWindowSamples       = 16
	defaultDetailMaxChars      = 200
)

// TransferProgress is one NDJSON progress record matching Python transfer_progress.py.
type TransferProgress struct {
	Event           string   `json:"event"`
	Stage           string   `json:"stage"`
	DownloadedBytes int64    `json:"downloaded_bytes"`
	TotalBytes      *int64   `json:"total_bytes"`
	BytesPerSecond  *float64 `json:"bytes_per_second"`
	Step            *int     `json:"step,omitempty"`
	StepTotal       *int     `json:"step_total,omitempty"`
	Percent         *float64 `json:"percent,omitempty"`
	Detail          string   `json:"detail,omitempty"`
}

// ProgressCallback receives emitted TransferProgress events in-process.
type ProgressCallback func(TransferProgress)

type rateSample struct {
	at    time.Time
	bytes int64
}

// ProgressEmitter emits throttled NDJSON transfer.progress events and/or invokes callbacks.
type ProgressEmitter struct {
	mu           sync.Mutex
	stream       io.Writer
	cb           ProgressCallback
	minInterval  time.Duration
	nowFunc      func() time.Time
	hasLastStage bool
	lastStage    string
	hasLastStep  bool
	lastStep     int
	hasLastEmit  bool
	lastEmitAt   time.Time
	window       []rateSample
	installer    InstallerProgress
}

// NewProgressEmitter constructs an emitter writing NDJSON lines to stream and/or invoking cb.
func NewProgressEmitter(stream io.Writer, cb ProgressCallback) *ProgressEmitter {
	return &ProgressEmitter{stream: stream, cb: cb, minInterval: defaultProgressMinInterval, nowFunc: time.Now}
}

// SetMinInterval overrides the minimum emission throttle interval (clamped >= 0).
func (e *ProgressEmitter) SetMinInterval(d time.Duration) {
	if e != nil {
		e.mu.Lock()
		e.minInterval = max(time.Duration(0), d)
		e.mu.Unlock()
	}
}

// SanitizeDetail collapses whitespace/newlines and truncates to maxChars runes (default 200).
func SanitizeDetail(raw string, maxChars int) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	clean := strings.Join(strings.Fields(b.String()), " ")
	if clean == "" {
		return ""
	}
	if maxChars <= 0 {
		maxChars = defaultDetailMaxChars
	}
	if runes := []rune(clean); len(runes) > maxChars {
		return string(runes[:maxChars])
	}
	return clean
}

func isDownloadingStage(stage string) bool {
	return stage == "downloading" || stage == "downloading_runtime" ||
		stage == "downloading_model" || strings.HasPrefix(stage, "downloading_")
}

func (e *ProgressEmitter) computeRateLocked(stage string, downloaded int64, now time.Time, transition bool) *float64 {
	if !isDownloadingStage(stage) {
		e.window = e.window[:0]
		return nil
	}
	if transition || len(e.window) == 0 || downloaded < e.window[len(e.window)-1].bytes {
		e.window = append(e.window[:0], rateSample{at: now, bytes: downloaded})
		return nil
	}
	e.window = append(e.window, rateSample{at: now, bytes: downloaded})
	cutoff := now.Add(-rateWindowDuration)
	for len(e.window) > 2 && !e.window[1].at.After(cutoff) {
		e.window = e.window[1:]
	}
	if len(e.window) > maxRateWindowSamples {
		e.window = append([]rateSample{e.window[0]}, e.window[len(e.window)-(maxRateWindowSamples-1):]...)
	}
	base := e.window[0]
	dt := now.Sub(base.at).Seconds()
	if dt <= 0 || downloaded <= base.bytes {
		return nil
	}
	rate := float64(downloaded-base.bytes) / dt
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 {
		return nil
	}
	rounded := math.Round(rate*100) / 100
	return &rounded
}

// feedInstaller runs one raw uv / pip line through the emitter-scoped installer parser.
func (e *ProgressEmitter) feedInstaller(line string) InstallerUpdate {
	if e == nil {
		return InstallerUpdate{Kind: InstallerLineIgnored}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.installer.Feed(line)
}

// Emit writes a throttled transfer.progress event on stage/step change, interval elapsed, or force.
func (e *ProgressEmitter) Emit(
	stage string, downloaded int64, total *int64,
	step, stepTotal *int, percent *float64, detail string, force bool,
) {
	if e == nil {
		return
	}
	e.mu.Lock()
	if e.stream == nil && e.cb == nil {
		e.mu.Unlock()
		return
	}
	now := e.nowFunc()
	stageChanged := !e.hasLastStage || stage != e.lastStage
	var clampedStep *int
	stepChanged := false
	if step != nil {
		v := max(0, *step)
		clampedStep = &v
		stepChanged = !e.hasLastStep || v != e.lastStep
	}
	if !force && !stageChanged && !stepChanged && e.hasLastEmit && now.Sub(e.lastEmitAt) < e.minInterval {
		e.mu.Unlock()
		return
	}
	dl := max(int64(0), downloaded)
	var totalOut *int64
	if total != nil && *total > 0 {
		v := *total
		totalOut = &v
	}
	var stepTotalOut *int
	if stepTotal != nil && *stepTotal > 0 {
		v := *stepTotal
		stepTotalOut = &v
	}
	var pctOut *float64
	if percent != nil && !math.IsNaN(*percent) && !math.IsInf(*percent, 0) {
		v := math.Round(math.Max(0, math.Min(100, *percent))*100) / 100
		pctOut = &v
	}
	ev := TransferProgress{
		Event: "transfer.progress", Stage: stage, DownloadedBytes: dl, TotalBytes: totalOut,
		BytesPerSecond: e.computeRateLocked(stage, dl, now, stageChanged),
		Step: clampedStep, StepTotal: stepTotalOut, Percent: pctOut,
		Detail: SanitizeDetail(detail, defaultDetailMaxChars),
	}
	if e.stream != nil {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if enc.Encode(ev) == nil {
			_, _ = e.stream.Write(buf.Bytes())
		}
	}
	e.hasLastStage, e.lastStage = true, stage
	if clampedStep != nil {
		e.hasLastStep, e.lastStep = true, *clampedStep
	}
	e.hasLastEmit, e.lastEmitAt = true, now
	if e.cb != nil {
		e.cb(ev)
	}
	e.mu.Unlock()
}

type progressContext struct {
	emitter       *ProgressEmitter
	baseOffset    int64
	reportedTotal *int64
	stage         string
	step          *int
	stepTotal     *int
	detail        string
}

func (p progressContext) emit(downloaded int64, force bool) {
	if p.emitter != nil {
		p.emitter.Emit(p.stage, p.baseOffset+downloaded, p.reportedTotal, p.step, p.stepTotal, nil, p.detail, force)
	}
}

// SyncDirectory fsyncs dir on Unix platforms (no-op on Windows, matching Python sync_directory).
func SyncDirectory(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	if sErr, cErr := f.Sync(), f.Close(); sErr != nil {
		return sErr
	} else {
		return cErr
	}
}

// PublishStagedDirectory fsyncs stagedDir and atomically renames it to targetDir without overwriting.
func PublishStagedDirectory(stagedDir, targetDir string) error {
	if err := SyncDirectory(stagedDir); err != nil {
		return diskErr(err)
	}
	if _, err := os.Lstat(targetDir); err == nil {
		return NewPrepError("output_exists", 2, nil)
	}
	if err := renamePathWithRetry(stagedDir, targetDir, true); err != nil {
		if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.EEXIST) ||
			errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.ENOTDIR) {
			return NewPrepError("output_exists", 2, nil)
		}
		return diskErr(err)
	}
	if err := SyncDirectory(filepath.Dir(targetDir)); err != nil {
		return diskErr(err)
	}
	return nil
}

// PublishFile atomically renames tempName to finalName inside dir and syncs dir.
func PublishFile(dir, tempName, finalName string) error {
	if err := renamePathWithRetry(filepath.Join(dir, tempName), filepath.Join(dir, finalName), false); err != nil {
		return diskErr(err)
	}
	if err := SyncDirectory(dir); err != nil {
		return diskErr(err)
	}
	return nil
}

// CleanupParts best-effort removes temporary .part files inside dir.
func CleanupParts(dir string, names ...string) {
	for _, name := range names {
		if name != "" {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func isSymlinkOrNonRegular(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()
}

func isNonSymlinkDir(info os.FileInfo) bool {
	return info != nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

func mapPreflightOSErr(err error) *PreparationError {
	if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return NewPrepError("output_exists", 2, nil)
	}
	return NewPrepError("io_error", 4, FailureDetails("preflight", ClassifyOSError(err)))
}

func resolveParentAndBase(absOut string) (string, error) {
	trimmed, vol := absOut, filepath.VolumeName(absOut)
	for len(trimmed) > len(vol)+1 && os.IsPathSeparator(trimmed[len(trimmed)-1]) {
		trimmed = trimmed[:len(trimmed)-1]
	}
	lastSep := strings.LastIndexAny(trimmed, `/\`)
	if lastSep < len(vol) {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	base := trimmed[lastSep+1:]
	if base == "" || base == "." || base == ".." {
		return "", NewPrepError("output_exists", 2, nil)
	}
	parent := trimmed[:lastSep]
	if parent == "" || parent == vol {
		parent = trimmed[:lastSep+1]
	}
	parentResolved, err := evidence.ResolvePathStrict(parent)
	if err != nil {
		return "", mapPreflightOSErr(err)
	}
	if pInfo, err := os.Stat(parentResolved); err != nil || !pInfo.IsDir() {
		return "", NewPrepError("io_error", 4, FailureDetails("preflight", ClassifyOSError(err)))
	}
	return filepath.Join(parentResolved, base), nil
}

// OpenOutputDirectory creates a fresh output directory (or validates and anchors an existing
// partial directory when resume=true), rejecting symlinks and unexpected files while preserving symlink/.. semantics.
func OpenOutputDirectory(outDir string, resume bool, allowedParts map[string]bool) (string, error) {
	return openOutputDirectoryChecked(outDir, resume, allowedParts, nil)
}

func openOutputDirectoryChecked(outDir string, resume bool, allowedParts, finalNames map[string]bool) (string, error) {
	if outDir == "" {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	absOut, err := evidence.AbsolutePreserveLinks(outDir)
	if err != nil {
		return "", mapPreflightOSErr(err)
	}
	info, lErr := os.Lstat(absOut)
	if !resume || errors.Is(lErr, os.ErrNotExist) {
		if lErr == nil {
			return "", NewPrepError("output_exists", 2, nil)
		}
		if !errors.Is(lErr, os.ErrNotExist) {
			return "", mapPreflightOSErr(lErr)
		}
		finalPath, err := resolveParentAndBase(absOut)
		if err != nil {
			return "", err
		}
		if err := os.Mkdir(finalPath, 0o755); err != nil {
			return "", mapPreflightOSErr(err)
		}
		return finalPath, nil
	}
	if lErr != nil {
		return "", mapPreflightOSErr(lErr)
	}
	if !isNonSymlinkDir(info) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	resolved, err := resolveParentAndBase(absOut)
	if err != nil {
		return "", err
	}
	if rInfo, err := os.Lstat(resolved); err != nil || !isNonSymlinkDir(rInfo) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return "", mapPreflightOSErr(err)
	}
	defer root.Close()
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return "", mapPreflightOSErr(err)
	}
	for _, ent := range entries {
		name := ent.Name()
		if finalNames[name] || !allowedParts[name] {
			return "", NewPrepError("output_exists", 2, nil)
		}
		if eInfo, err := root.Lstat(name); err != nil || isSymlinkOrNonRegular(eInfo) {
			return "", NewPrepError("output_exists", 2, nil)
		}
	}
	return resolved, nil
}

func preflightModelAcquireOutDir(outDir string, resume bool, finalNames ...string) error {
	if outDir == "" {
		return NewPrepError("invalid_input", 2, nil)
	}
	absOut, err := evidence.AbsolutePreserveLinks(outDir)
	if err != nil {
		return mapPreflightOSErr(err)
	}
	info, lErr := os.Lstat(absOut)
	if errors.Is(lErr, os.ErrNotExist) {
		return nil
	}
	if lErr != nil {
		return mapPreflightOSErr(lErr)
	}
	if !resume || !isNonSymlinkDir(info) {
		return NewPrepError("output_exists", 2, nil)
	}
	return preflightResumeOutputDir(absOut, finalNames...)
}

func preflightResumeOutputDir(absOut string, finalNames ...string) error {
	checks := append([]string{"source.json"}, finalNames...)
	for _, name := range checks {
		if name == "" {
			continue
		}
		if _, err := os.Lstat(filepath.Join(absOut, name)); err == nil {
			return NewPrepError("output_exists", 2, nil)
		} else if !errors.Is(err, os.ErrNotExist) {
			return mapPreflightOSErr(err)
		}
	}
	return nil
}

func hashRegularFile(path string) (int64, string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, "", err
	}
	if isSymlinkOrNonRegular(info) {
		return 0, "", NewPrepError("output_exists", 2, nil)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := fileio.CopyHashFile(nil, h, f, info.Size())
	return n, hex.EncodeToString(h.Sum(nil)), err
}

type syncingFileWriter struct{ f *os.File }

func (w *syncingFileWriter) Write(p []byte) (int, error) { return w.f.Write(p) }
func (w *syncingFileWriter) Close() error {
	sErr, cErr := w.f.Sync(), w.f.Close()
	if sErr != nil {
		return sErr
	}
	return cErr
}
