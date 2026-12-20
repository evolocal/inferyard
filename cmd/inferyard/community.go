package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"inferyard/internal/community"
	"inferyard/internal/platforms"
)

var feedbackHardwareSnapshotFn = platforms.HardwareSnapshot

type repeatedStringFlag []string

func (f *repeatedStringFlag) String() string { return strings.Join(*f, ",") }
func (f *repeatedStringFlag) Set(v string) error {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return fmt.Errorf("--screenshot path must not be empty")
	}
	*f = append(*f, trimmed)
	return nil
}

func runAuth(args []string) int {
	return dispatchSubcommand("auth", args, "login | status | logout", map[string]func([]string) int{
		"status": func(a []string) int {
			fs := flag.NewFlagSet("auth status", flag.ContinueOnError)
			if code, ok := parseFlags(fs, "auth status", a, flagSpec{}); !ok {
				return code
			}
			st := community.CLIAuthStatus()
			status := "unauthenticated"
			if st.Authenticated {
				status = "authenticated"
			}
			return emitOK("auth status", status, st)
		},
		"logout": func(a []string) int {
			fs := flag.NewFlagSet("auth logout", flag.ContinueOnError)
			if code, ok := parseFlags(fs, "auth logout", a, flagSpec{}); !ok {
				return code
			}
			res, err := community.LogoutWithResult()
			if err != nil {
				return emitIOError("auth logout", err)
			}
			return emitOK("auth logout", "logged_out", res)
		},
		"login": runAuthLogin,
	})
}

func runAuthLogin(args []string) int {
	fs := flag.NewFlagSet("auth login", flag.ContinueOnError)
	timeoutSec := fs.Float64("timeout-seconds", 180.0, "OAuth login timeout in seconds")
	if code, ok := parseFlags(fs, "auth login", args, flagSpec{}); !ok {
		return code
	}
	if *timeoutSec <= 0 {
		return emitArgumentError("auth login", "--timeout-seconds must be positive")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec*float64(time.Second)))
	defer cancel()
	creds, err := community.LoginWithGitHub(ctx, community.OpenBrowser, nil)
	if err != nil {
		return emitBlocked("auth login", "auth login", err.Error())
	}
	return emitOK("auth login", "authenticated", map[string]any{
		"authenticated": true, "user_id": creds.UserID, "github_login": creds.GitHubLogin,
		"credentials_path": community.AuthCredentialsPath(), "workspace_url": community.WebsiteURL() + "/me",
	})
}

func runSubmit(args []string) int {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	runPath := fs.String("run", "", "sealed run directory path (required)")
	artifactID := fs.String("artifact-id", "", "optional explicit catalog artifact ID")
	visibility := fs.String("visibility", "public", "submission visibility: public | anonymous")
	note := fs.String("note", "", "optional note (<= 280 UTF-16 code units)")
	modelsDir := fs.String("models-dir", "", "optional models directory")
	dryRun := fs.Bool("dry-run", false, "preview submission payload without uploading")
	if code, ok := parseFlags(fs, "submit", args, flagSpec{}); !ok {
		return code
	}
	trimmedRun, trimmedModels := canonicalPath(*runPath), canonicalPath(*modelsDir)
	if trimmedRun == "" {
		return emitArgumentError("submit", "--run is required")
	}
	res, err := community.SubmitRunDir(context.Background(), trimmedRun, community.ProjectOptions{
		Visibility: strings.TrimSpace(*visibility), Note: *note, ArtifactID: strings.TrimSpace(*artifactID), ModelsDir: trimmedModels,
	}, *dryRun, nil)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && trimmedModels != "" && strings.Contains(err.Error(), "model catalog") {
			return emitIOError("submit", err)
		}
		return emitBlocked("submit", "submit", err.Error())
	}
	status := "submitted"
	if *dryRun {
		status = "previewed"
	} else {
		status = cmp.Or(res.Outcome, res.Status, status)
	}
	return emitOK("submit", status, res)
}

type feedbackDryRunAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Width       *int   `json:"width,omitempty"`
	Height      *int   `json:"height,omitempty"`
}

func runFeedback(args []string) int {
	fs := flag.NewFlagSet("feedback", flag.ContinueOnError)
	category := fs.String("category", community.FeedbackCategoryBug, "feedback category: bug | feature | model_request | other")
	title := fs.String("title", "", "concise feedback title (required, 1..140 chars)")
	body := fs.String("body", "", "optional detailed description (<= 4000 chars)")
	errorCode := fs.String("error-code", "", "optional error code (<= 120 chars)")
	attachEnv := fs.Bool("attach-env", true, "attach redacted local hardware and CLI version diagnostics")
	dryRun := fs.Bool("dry-run", false, "preview feedback payload (with redacted diagnostics) without uploading")
	var screenshots repeatedStringFlag
	fs.Var(&screenshots, "screenshot", "path to a PNG, JPEG, or WebP screenshot (repeatable, up to 3, max 5 MiB each)")
	if code, ok := parseFlags(fs, "feedback", args, flagSpec{}); !ok {
		return code
	}
	cat, trimmedTitle := strings.TrimSpace(*category), strings.TrimSpace(*title)
	if !community.IsValidFeedbackCategory(cat) {
		return emitArgumentError("feedback", "--category must be one of: bug, feature, model_request, other")
	}
	if trimmedTitle == "" {
		return emitArgumentError("feedback", "--title is required")
	}
	if len(screenshots) > community.MaxFeedbackAttachments {
		return emitArgumentError("feedback", fmt.Sprintf("too_many_screenshots: at most %d --screenshot flags allowed", community.MaxFeedbackAttachments))
	}
	payload := community.FeedbackPayload{
		SchemaVersion: community.FeedbackSchemaVersion, Source: community.FeedbackSourceCLI,
		Category: cat, Title: trimmedTitle, Description: strings.TrimSpace(*body), ErrorCode: strings.TrimSpace(*errorCode),
	}
	if *attachEnv {
		cliVer := effectiveVersion()
		var hw community.FeedbackHardwareSummary
		if feedbackHardwareSnapshotFn != nil {
			hCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if snap, err := feedbackHardwareSnapshotFn(hCtx, ""); err == nil && len(snap) > 0 {
				hw = community.ExtractFeedbackHardware(snap)
			}
			cancel()
		}
		diag := community.BuildFeedbackDiagnostics(community.FeedbackDiagnosticsInput{
			Client: community.FeedbackSourceCLI, CLIVersion: cliVer, OS: runtime.GOOS, Arch: runtime.GOARCH,
			OSVersion: hw.OSVersion, HardwareLabel: hw.HardwareLabel, HardwareClass: hw.HardwareClass,
			CPU: hw.CPU, MemoryGB: hw.MemoryGB, GPUs: hw.GPUs, ErrorCode: payload.ErrorCode,
		})
		payload.AppVersion, payload.OSPlatform = cliVer, runtime.GOOS+"/"+runtime.GOARCH
		payload.HardwareLabel, payload.HardwareClass, payload.Diagnostics = diag.HardwareLabel, diag.HardwareClass, diag
		community.FitFeedbackPayload(&payload)
	}
	if err := community.ValidateFeedbackPayload(&payload); err != nil {
		return emitArgumentError("feedback", err.Error())
	}
	attachments := make([]community.FeedbackAttachmentUpload, 0, len(screenshots))
	for i, p := range screenshots {
		att, err := community.LoadFeedbackAttachmentFile(p)
		if err != nil {
			return emitArgumentError("feedback", fmt.Sprintf("invalid --screenshot %q: %v", p, err))
		}
		if i > 0 {
			att.Filename = community.SanitizeFeedbackAttachmentFilename(filepath.Base(p), filepath.Ext(att.Filename), i)
		}
		attachments = append(attachments, att)
	}
	if *dryRun {
		if len(attachments) == 0 {
			return emitOK("feedback", "previewed", payload)
		}
		previewAtts := make([]feedbackDryRunAttachment, len(attachments))
		for i, att := range attachments {
			item := feedbackDryRunAttachment{Filename: att.Filename, ContentType: att.ContentType, SizeBytes: int64(len(att.Data))}
			if att.Width > 0 {
				w := att.Width
				item.Width = &w
			}
			if att.Height > 0 {
				h := att.Height
				item.Height = &h
			}
			previewAtts[i] = item
		}
		return emitOK("feedback", "previewed", struct {
			community.FeedbackPayload
			Attachments []feedbackDryRunAttachment `json:"attachments,omitempty"`
		}{FeedbackPayload: payload, Attachments: previewAtts})
	}
	timeout := 30 * time.Second
	if len(attachments) > 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := community.SubmitFeedback(ctx, payload, community.SubmitFeedbackOptions{Attachments: attachments})
	if err != nil {
		return emitBlocked("feedback", "feedback", err.Error())
	}
	return emitOK("feedback", "created", res)
}
