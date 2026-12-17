package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"inferyard/internal/community"
	"inferyard/internal/platforms"
)

var feedbackHardwareSnapshotFn = platforms.HardwareSnapshot

type repeatedStringFlag []string

func (f *repeatedStringFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *repeatedStringFlag) Set(v string) error {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return fmt.Errorf("--screenshot path must not be empty")
	}
	*f = append(*f, trimmed)
	return nil
}

type feedbackCLIOptions struct {
	category    string
	title       string
	body        string
	errorCode   string
	screenshots []string
	attachEnv   bool
	dryRun      bool
}

type feedbackDryRunAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Width       *int   `json:"width,omitempty"`
	Height      *int   `json:"height,omitempty"`
}

type feedbackDryRunPreview struct {
	community.FeedbackPayload
	Attachments []feedbackDryRunAttachment `json:"attachments,omitempty"`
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
	attachments, err := loadCLIFeedbackAttachments(opts.screenshots)
	if err != nil {
		return emitArgumentError("feedback", err.Error())
	}
	if opts.dryRun {
		if len(attachments) == 0 {
			return emitOK("feedback", "previewed", payload)
		}
		return emitOK("feedback", "previewed", feedbackDryRunPreview{
			FeedbackPayload: payload,
			Attachments:     buildFeedbackDryRunAttachments(attachments),
		})
	}
	timeout := 30 * time.Second
	if len(attachments) > 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := community.SubmitFeedback(ctx, payload, community.SubmitFeedbackOptions{
		Attachments: attachments,
	})
	if err != nil {
		return emitBlocked("feedback", "feedback", err.Error())
	}
	return emitOK("feedback", "created", res)
}

func loadCLIFeedbackAttachments(paths []string) ([]community.FeedbackAttachmentUpload, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if len(paths) > community.MaxFeedbackAttachments {
		return nil, fmt.Errorf("%w: at most %d --screenshot flags allowed", community.ErrTooManyScreenshots, community.MaxFeedbackAttachments)
	}
	loaded := make([]community.FeedbackAttachmentUpload, 0, len(paths))
	for i, p := range paths {
		att, err := community.LoadFeedbackAttachmentFile(p)
		if err != nil {
			return nil, fmt.Errorf("invalid --screenshot %q: %w", p, err)
		}
		if i > 0 {
			att.Filename = community.SanitizeFeedbackAttachmentFilename(filepath.Base(p), filepath.Ext(att.Filename), i)
		}
		loaded = append(loaded, att)
	}
	return loaded, nil
}

func buildFeedbackDryRunAttachments(attachments []community.FeedbackAttachmentUpload) []feedbackDryRunAttachment {
	out := make([]feedbackDryRunAttachment, 0, len(attachments))
	for _, att := range attachments {
		item := feedbackDryRunAttachment{
			Filename:    att.Filename,
			ContentType: att.ContentType,
			SizeBytes:   int64(len(att.Data)),
		}
		if att.Width > 0 {
			w := att.Width
			item.Width = &w
		}
		if att.Height > 0 {
			h := att.Height
			item.Height = &h
		}
		out = append(out, item)
	}
	return out
}

func parseFeedbackFlags(args []string) (feedbackCLIOptions, int, bool) {
	fs := flag.NewFlagSet("feedback", flag.ContinueOnError)
	category := fs.String("category", community.FeedbackCategoryBug, "feedback category: bug | feature | model_request | other")
	title := fs.String("title", "", "concise feedback title (required, 1..140 chars)")
	body := fs.String("body", "", "optional detailed description (<= 4000 chars)")
	errorCode := fs.String("error-code", "", "optional error code (<= 120 chars)")
	attachEnv := fs.Bool("attach-env", true, "attach redacted local hardware and CLI version diagnostics")
	dryRun := fs.Bool("dry-run", false, "preview feedback payload (with redacted diagnostics) without uploading")
	var screenshots repeatedStringFlag
	fs.Var(&screenshots, "screenshot", "path to a PNG, JPEG, or WebP screenshot (repeatable, up to 3, max 5 MiB each)")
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
	if len(screenshots) > community.MaxFeedbackAttachments {
		return feedbackCLIOptions{}, emitArgumentError("feedback", fmt.Sprintf("too_many_screenshots: at most %d --screenshot flags allowed", community.MaxFeedbackAttachments)), false
	}
	return feedbackCLIOptions{
		category:    cat,
		title:       trimmedTitle,
		body:        strings.TrimSpace(*body),
		errorCode:   strings.TrimSpace(*errorCode),
		screenshots: []string(screenshots),
		attachEnv:   *attachEnv,
		dryRun:      *dryRun,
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
