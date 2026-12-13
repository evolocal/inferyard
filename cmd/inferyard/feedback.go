package main

import (
	"context"
	"flag"
	"runtime"
	"strings"
	"time"

	"inferyard/internal/community"
	"inferyard/internal/platforms"
)

var feedbackHardwareSnapshotFn = platforms.HardwareSnapshot

type feedbackCLIOptions struct {
	category  string
	title     string
	body      string
	errorCode string
	attachEnv bool
	dryRun    bool
}

func runFeedback(args []string) int {
	opts, code, ok := parseFeedbackFlags(args)
	if !ok {
		return code
	}
	payload := buildCLIFeedbackPayload(opts)
	if err := community.ValidateFeedbackPayload(&payload); err != nil {
		return emitArgumentError("feedback", err.Error())
	}
	if opts.dryRun {
		return emitOK("feedback", "previewed", payload)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := community.SubmitFeedback(ctx, payload, community.SubmitFeedbackOptions{})
	if err != nil {
		return emitBlocked("feedback", "feedback", err.Error())
	}
	return emitOK("feedback", "created", res)
}

func parseFeedbackFlags(args []string) (feedbackCLIOptions, int, bool) {
	fs := flag.NewFlagSet("feedback", flag.ContinueOnError)
	category := fs.String("category", community.FeedbackCategoryBug, "feedback category: bug | feature | model_request | other")
	title := fs.String("title", "", "concise feedback title (required, 1..140 chars)")
	body := fs.String("body", "", "optional detailed description (<= 4000 chars)")
	errorCode := fs.String("error-code", "", "optional error code (<= 120 chars)")
	attachEnv := fs.Bool("attach-env", true, "attach redacted local hardware and CLI version diagnostics")
	dryRun := fs.Bool("dry-run", false, "preview feedback payload (with redacted diagnostics) without uploading")
	if code, ok := parseFlagSet(fs, "feedback", args); !ok {
		return feedbackCLIOptions{}, code, false
	}
	if fs.NArg() > 0 {
		return feedbackCLIOptions{}, emitArgumentError("feedback", "unexpected positional arguments"), false
	}
	cat := strings.TrimSpace(*category)
	if !community.IsValidFeedbackCategory(cat) {
		return feedbackCLIOptions{}, emitArgumentError("feedback", "--category must be one of: bug, feature, model_request, other"), false
	}
	trimmedTitle := strings.TrimSpace(*title)
	if trimmedTitle == "" {
		return feedbackCLIOptions{}, emitArgumentError("feedback", "--title is required"), false
	}
	return feedbackCLIOptions{
		category:  cat,
		title:     trimmedTitle,
		body:      strings.TrimSpace(*body),
		errorCode: strings.TrimSpace(*errorCode),
		attachEnv: *attachEnv,
		dryRun:    *dryRun,
	}, exitOK, true
}

func buildCLIFeedbackPayload(opts feedbackCLIOptions) community.FeedbackPayload {
	payload := community.FeedbackPayload{
		SchemaVersion: community.FeedbackSchemaVersion,
		Source:        community.FeedbackSourceCLI,
		Category:      opts.category,
		Title:         opts.title,
		Description:   opts.body,
		ErrorCode:     opts.errorCode,
	}
	if !opts.attachEnv {
		return payload
	}
	cliVer := effectiveVersion()
	hw := collectCLIFeedbackHardware()
	diag := community.BuildFeedbackDiagnostics(community.FeedbackDiagnosticsInput{
		Client:        community.FeedbackSourceCLI,
		CLIVersion:    cliVer,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		OSVersion:     hw.OSVersion,
		HardwareLabel: hw.HardwareLabel,
		HardwareClass: hw.HardwareClass,
		CPU:           hw.CPU,
		MemoryGB:      hw.MemoryGB,
		GPUs:          hw.GPUs,
		ErrorCode:     payload.ErrorCode,
	})
	payload.AppVersion = cliVer
	payload.OSPlatform = runtime.GOOS + "/" + runtime.GOARCH
	payload.HardwareLabel = diag.HardwareLabel
	payload.HardwareClass = diag.HardwareClass
	payload.Diagnostics = diag
	community.FitFeedbackPayload(&payload)
	return payload
}

func collectCLIFeedbackHardware() community.FeedbackHardwareSummary {
	probe := feedbackHardwareSnapshotFn
	if probe == nil {
		return community.FeedbackHardwareSummary{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snap, err := probe(ctx, "")
	if err != nil || len(snap) == 0 {
		return community.FeedbackHardwareSummary{}
	}
	return community.ExtractFeedbackHardware(snap)
}
