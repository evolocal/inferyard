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

func runFeedback(args []string) int {
	fs := flag.NewFlagSet("feedback", flag.ContinueOnError)
	category := fs.String("category", community.FeedbackCategoryBug, "feedback category: bug | feature | model_request | other")
	title := fs.String("title", "", "concise feedback title (required, 1..140 chars)")
	body := fs.String("body", "", "optional detailed description (<= 4000 chars)")
	errorCode := fs.String("error-code", "", "optional error code (<= 120 chars)")
	attachEnv := fs.Bool("attach-env", true, "attach redacted local hardware and CLI version diagnostics")
	dryRun := fs.Bool("dry-run", false, "preview feedback payload (with redacted diagnostics) without uploading")
	if code, ok := parseFlagSet(fs, "feedback", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("feedback", "unexpected positional arguments")
	}

	cat := strings.TrimSpace(*category)
	if !community.IsValidFeedbackCategory(cat) {
		return emitArgumentError("feedback", "--category must be one of: bug, feature, model_request, other")
	}
	trimmedTitle := strings.TrimSpace(*title)
	if trimmedTitle == "" {
		return emitArgumentError("feedback", "--title is required")
	}

	payload := community.FeedbackPayload{
		SchemaVersion: community.FeedbackSchemaVersion,
		Source:        community.FeedbackSourceCLI,
		Category:      cat,
		Title:         trimmedTitle,
		Description:   strings.TrimSpace(*body),
		ErrorCode:     strings.TrimSpace(*errorCode),
	}

	if *attachEnv {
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
	}

	if err := community.ValidateFeedbackPayload(&payload); err != nil {
		return emitArgumentError("feedback", err.Error())
	}
	if *dryRun {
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
