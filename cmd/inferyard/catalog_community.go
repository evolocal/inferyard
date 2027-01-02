package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"inferyard/internal/bundles"
	"inferyard/internal/catalog"
	"inferyard/internal/cleanup"
	"inferyard/internal/community"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const catalogRecSpec = "intent~{all|balanced|coding|fast|quality|long_context}=all curation~{all|verified|pending}=all engine~=all only-compatible:b quality-floor:f hardware-json~ models-dir~"

var (
	feedbackHardwareSnapshotFn = platforms.HardwareSnapshot
	authOpenBrowserFn          = community.OpenBrowser
	authLoginHTTPClient        *http.Client
	cleanStdoutIsTTY           = func() bool { return isTerminalFile(os.Stdout) }
)

func init() {
	registerCmds(map[string]func([]string) int{
		"bundles": sub("bundles", "list | verify [bundle_target]", map[string]func([]string) int{
			"list": optCmd("bundles list", "", func(*parsedOpts) int {
				det, err := bundles.List()
				return okOrErr("bundles list", "listed", det, err, rawBlockedCfg)
			}),
			"verify": optCmdEx("bundles verify", "", 1, "", func(a *parsedOpts) int {
				det, err := bundles.Verify(a.fs.Arg(0))
				return okOrErr("bundles verify", "verified", det, err, rawBlockedCfg)
			}),
		}),
		"catalogue": optCmd("catalogue", "kind", func(a *parsedOpts) int {
			if strings.TrimSpace(a.s("kind")) == "" {
				return emitArgumentError("catalogue", "--kind is required (methods | metrics | components)")
			}
			det, err := bundles.CatalogueByKind(a.s("kind"))
			return okOrErr("catalogue", "listed", det, err, rawBlockedCfg)
		}),
		"assets": sub("assets", "scan", map[string]func([]string) int{"scan": optCmd("assets scan", "models-root:ss engine-root:ss include-engine-meta:b+", handleAssetsScan)}),
		"clean":  optCmd("clean", "workspace matrix-dir scope~="+cleanup.ScopeIntermediates+" dry-run:b+ yes:b+ json:b+", handleClean),
		"catalog": sub("catalog", "list | recommend | verify | refresh | pending | plan-matrix | import-evidence | add | block | build-bundle", map[string]func([]string) int{
			"list":      optCmd("catalog list", catalogRecSpec, func(a *parsedOpts) int { return handleCatalogRecommend("catalog list", "listed", a) }),
			"recommend": optCmd("catalog recommend", catalogRecSpec, func(a *parsedOpts) int { return handleCatalogRecommend("catalog recommend", "recommended", a) }),
			"verify": optCmd("catalog verify", "models-dir~", func(a *parsedOpts) int {
				rep, err := catalog.VerifyModelsDir(a.s("models-dir"))
				if err != nil {
					return emitIOError("catalog verify", err)
				}
				if len(rep.Errors) > 0 {
					return emitStatus(exitBlocked, "catalog verify", "invalid", "incomplete", nil, []string{"catalog_invalid"}, rep)
				}
				return emitOK("catalog verify", "verified", rep)
			}),
			"refresh": optCmd("catalog refresh", "url~ expected-sha256~ proxy-origin~", func(a *parsedOpts) int {
				res := catalog.RefreshRemoteWithOptions(context.Background(), catalog.RefreshOptions{URL: a.s("url"), ExpectedSHA256: a.s("expected-sha256"), ProxyOrigin: a.s("proxy-origin")})
				if slices.Contains([]string{"updated", "not_modified", "offline_fallback"}, res.Status) {
					return emitOK("catalog refresh", res.Status, res)
				}
				return emitStatus(exitBlocked, "catalog refresh", res.Status, "incomplete", nil, []string{"catalog_refresh_failed"}, res)
			}),
			"pending": optCmd("catalog pending", "platform~{Darwin|Windows|Linux} suite~=zh-core models-dir~", func(a *parsedOpts) int {
				rep, err := catalog.ListPending(a.s("models-dir"), a.s("platform"), a.s("suite"))
				return okOrIO("catalog pending", "listed", rep, err)
			}),
			"plan-matrix": optCmd("catalog plan-matrix", "node hardware-json$ assets-json$ suite=zh-core reasoning-mode=on out$ models-dir$", func(a *parsedOpts) int {
				if rm := a.s("reasoning-mode"); rm != "off" && rm != "on" {
					return emitArgumentError("catalog plan-matrix", fmt.Sprintf("invalid --reasoning-mode %q: choose from 'off', 'on'", rm))
				}
				bundle, status, err := catalog.PlanPendingMatrixCommand(catalog.PlanMatrixCommandOptions{ModelsDir: a.s("models-dir"), HardwareJSON: a.s("hardware-json"), AssetsJSON: a.s("assets-json"), Node: a.s("node"), Suite: a.s("suite"), ReasoningMode: a.s("reasoning-mode"), ExpectedVersion: effectiveVersion(), OutPath: a.s("out")})
				return okOrErr("catalog plan-matrix", status, bundle, err, cmdErrCfg{})
			}),
			"import-evidence": optCmd("catalog import-evidence", "report!$ artifact-id models-dir$", func(a *parsedOpts) int {
				res, err := catalog.ImportEvidence(a.s("report"), catalog.ImportEvidenceOptions{ModelsDir: a.s("models-dir"), ArtifactID: a.s("artifact-id")})
				if err != nil {
					return emitCmdError("catalog import-evidence", err, cmdErrCfg{})
				}
				if len(res.Imported) == 0 {
					return emitStatus(exitBlocked, "catalog import-evidence", "rejected", "incomplete", nil, []string{}, res)
				}
				return emitOK("catalog import-evidence", "imported", res)
			}),
			"add":   optCmd("catalog add", "source mirror-source no-mirror-probe:b+ model artifact-id title engine=llama-cpp quantization summary-en summary-zh token-env proxy-origin models-dir$", handleCatalogAdd),
			"block": optCmd("catalog block", catalogBlockSpec, handleCatalogBlock),
			"build-bundle": optCmd("catalog build-bundle", "models-dir# out~% sha256-out~ meta-out~ source-commit~", func(a *parsedOpts) int {
				res, err := catalog.BuildCatalogBundle(a.s("models-dir"), catalog.BuildBundleOptions{OutPath: a.s("out"), SHA256Out: a.s("sha256-out"), MetaOut: a.s("meta-out"), SourceCommit: a.s("source-commit")})
				if err != nil && strings.HasPrefix(err.Error(), "catalog validation failed:") {
					return emitBlocked("catalog build-bundle", "catalog", err.Error())
				}
				return okOrIO("catalog build-bundle", "built", res, err)
			}),
		}),
		"auth": sub("auth", "login | status | logout", map[string]func([]string) int{
			"status": optCmd("auth status", "", func(*parsedOpts) int {
				st := community.CLIAuthStatus()
				return emitOK("auth status", pick(st.Authenticated, "authenticated", "unauthenticated"), st)
			}),
			"logout": optCmd("auth logout", "", func(*parsedOpts) int {
				res, err := community.LogoutWithResult()
				return okOrIO("auth logout", "logged_out", res, err)
			}),
			"login": optCmd("auth login", "timeout-seconds:f=180 no-browser:b+ port:i=0", handleAuthLogin),
		}),
		"submit":   optCmd("submit", "run#% artifact-id~ visibility~=public note models-dir# dry-run:b", handleSubmit),
		"feedback": runFeedback,
	})
}

func handleAssetsScan(a *parsedOpts) int {
	const cmd, ioMsg = "assets scan", "asset scan failed: io_error"
	absM, errM := preserveLinkPaths(a.ss("models-root"))
	absE, errE := preserveLinkPaths(a.ss("engine-root"))
	if errM != nil || errE != nil {
		return emitIOFailure(cmd, ioMsg)
	}
	ctx, stop := signalCtx()
	defer stop()
	if exec, err := platforms.ScanAssets(ctx, platforms.ScanAssetsOptions{ModelsRoots: absM, EngineRoots: absE, IncludeEngineMeta: a.b("include-engine-meta")}); exec == nil {
		return emitExecStatus(cmd, ioMsg, ctx, err, 0, "", "", nil, nil, nil, false)
	} else {
		return emitExecStatus(cmd, pick(exec.ExitCode == exitError, "asset scan failed: "+cmp.Or(strings.TrimSpace(exec.ErrReason), "io_error"), ioMsg), ctx, err, exec.ExitCode, exec.Status, exec.Completeness, nil, exec.Limitations, exec.Details, true)
	}
}

func handleClean(a *parsedOpts) int {
	const cmd = "clean"
	hasWS, hasMX := a.has("workspace"), a.has("matrix-dir")
	if c := checkArgs(cmd,
		argCheck{hasWS && hasMX, "--workspace and --matrix-dir are mutually exclusive"},
		argCheck{hasWS && strings.TrimSpace(a.s("workspace")) == "", "--workspace must not be empty"},
		argCheck{hasMX && strings.TrimSpace(a.s("matrix-dir")) == "", "--matrix-dir must not be empty"},
	); c >= 0 {
		return c
	}
	ws, mx := a.s("workspace"), a.s("matrix-dir")
	var err error
	if hasWS {
		ws, err = evidence.AbsolutePreserveLinks(ws)
	} else if hasMX {
		mx, err = evidence.AbsolutePreserveLinks(mx)
	}
	if err != nil {
		return emitIOFailure(cmd, "")
	}
	res, err := cleanup.Run(cleanup.Options{Workspace: ws, MatrixDir: mx, Scope: a.s("scope"), DryRun: a.b("dry-run"), Yes: a.b("yes")})
	if err != nil {
		if be, ok := cleanup.IsBlocked(err); ok {
			det := map[string]any{"reason": be.Code}
			if strings.TrimSpace(be.Message) != "" {
				det["message"] = be.Message
			}
			if strings.TrimSpace(be.Field) != "" {
				det["field"] = be.Field
			}
			return emitFailure(cmd, exitBlocked, "blocked", be.Code, fmt.Sprintf("%s blocked (%s): %s", cmd, be.Code, be.Message), det)
		}
		return emitIOError(cmd, err)
	}
	if !a.b("json") && cleanStdoutIsTTY() {
		printCleanHuman(os.Stdout, res)
		return exitOK
	}
	return emitOK(cmd, pick(res.DryRun, "dry_run", "cleaned"), res.ToDetails())
}

func printCleanHuman(w io.Writer, res cleanup.Result) {
	if res.DryRun {
		_, _ = fmt.Fprintf(w, "Clean dry run (%s, scope=%s): %d target(s), would reclaim %d bytes\n", res.Mode, res.Scope, len(res.Targets), res.ReclaimedBytes)
	} else {
		_, _ = fmt.Fprintf(w, "Cleaned (%s, scope=%s): removed %d/%d target(s), reclaimed %d bytes\n", res.Mode, res.Scope, len(res.Removed), len(res.Targets), res.ReclaimedBytes)
	}
	for _, target := range res.Targets {
		_, _ = fmt.Fprintf(w, "  - %s\n", target)
	}
}

func handleCatalogRecommend(cmd, okStatus string, a *parsedOpts) int {
	var hw catalog.HardwareProfile
	if p := a.s("hardware-json"); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return emitIOError(cmd, err)
		}
		var check map[string]any
		if json.Unmarshal(raw, &check) != nil || check == nil {
			return emitBlocked(cmd, "hardware_json", "hardware-json must be a JSON object")
		}
		hw = catalog.ExtractHardwareProfile(raw)
	} else {
		cwd, _ := os.Getwd()
		hw = catalog.DetectLocalHardware(cwd)
	}
	opts := catalog.RecommendOptions{Intent: a.s("intent"), Curation: a.s("curation"), Engine: a.s("engine"), OnlyCompatible: a.b("only-compatible")}
	if a.has("quality-floor") {
		qf := a.f("quality-floor")
		if math.IsNaN(qf) || math.IsInf(qf, 0) || qf < 0 || qf > 1 {
			return emitArgumentError(cmd, "--quality-floor must be between 0 and 1")
		}
		opts.QualityFloor = &qf
	}
	if dir := a.s("models-dir"); dir != "" {
		snap, err := catalog.BuildRecommendationSnapshotFromProfile(canonicalPath(dir), hw, opts)
		return okOrIO(cmd, okStatus, snap, err)
	}
	cat, ev, srcKind, err := catalog.LoadBestCatalog()
	if err != nil {
		return emitIOError(cmd, err)
	}
	snap := catalog.RecommendCatalog(cat, ev, hw, opts)
	if srcKind != "" {
		snap.SourceKind = srcKind
	}
	return emitOK(cmd, okStatus, snap)
}

func handleCatalogAdd(a *parsedOpts) int {
	if !a.has("source") || !a.has("model") {
		return emitArgumentError("catalog add", "--source and --model are required")
	}
	ctx, stop := termCtx()
	defer stop()
	res, err := catalog.AddCatalogEntry(ctx, a.s("source"), a.s("model"), a.s("models-dir"), catalog.CatalogAddOptions{
		ArtifactID: a.s("artifact-id"), Title: a.s("title"), Engine: a.s("engine"), Quantization: a.s("quantization"),
		SummaryEN: a.s("summary-en"), SummaryZH: a.s("summary-zh"), TokenEnv: a.s("token-env"), ProxyOrigin: a.s("proxy-origin"),
		MirrorSourceURL: a.s("mirror-source"), NoMirrorProbe: a.b("no-mirror-probe"),
	})
	return okOrErr("catalog add", "added", res, err, cmdErrCfg{ctx: ctx, label: "catalog add failed", successStatus: "added", includeCause: true})
}

func handleAuthLogin(a *parsedOpts) int {
	timeoutSec := a.f("timeout-seconds")
	if math.IsNaN(timeoutSec) || math.IsInf(timeoutSec, 0) || timeoutSec <= 0 {
		return emitArgumentError("auth login", "--timeout-seconds must be positive")
	}
	port := a.i("port")
	if port < 0 || port > 65535 {
		return emitArgumentError("auth login", "--port must be between 0 and 65535")
	}
	noBrowser := a.b("no-browser")
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec*float64(time.Second)))
	defer cancel()
	creds, err := community.LoginWithGitHubOptions(ctx, community.GitHubLoginOptions{
		Port:        port,
		NoBrowser:   noBrowser,
		OpenBrowser: authOpenBrowserFn,
		OnAuthURL: func(authURL string, callbackPort int) {
			_, _ = fmt.Fprintf(os.Stderr, "Open this URL to sign in with GitHub:\n  %s\nWaiting for OAuth callback on http://127.0.0.1:%d/auth/callback\n", authURL, callbackPort)
			if noBrowser {
				_, _ = fmt.Fprintf(os.Stderr, "Headless / SSH session: forward the callback port from your local machine:\n  ssh -L %d:127.0.0.1:%d <host>\n", callbackPort, callbackPort)
			}
		},
		OnBrowserOpenError: func(openErr error, _ string, callbackPort int) {
			_, _ = fmt.Fprintf(os.Stderr, "Warning: could not open browser automatically (%v). Open the URL above manually; still waiting for callback.\nHeadless / SSH session: forward the callback port from your local machine:\n  ssh -L %d:127.0.0.1:%d <host>\n", openErr, callbackPort, callbackPort)
		},
	}, authLoginHTTPClient)
	if err != nil {
		return emitBlocked("auth login", "auth login", err.Error())
	}
	return emitOK("auth login", "authenticated", map[string]any{
		"authenticated": true, "user_id": creds.UserID, "github_login": creds.GitHubLogin,
		"credentials_path": community.AuthCredentialsPath(), "workspace_url": community.WebsiteURL() + "/me",
	})
}

func handleSubmit(a *parsedOpts) int {
	res, err := community.SubmitRunDir(context.Background(), a.s("run"), community.ProjectOptions{
		Visibility: a.s("visibility"), Note: a.s("note"), ArtifactID: a.s("artifact-id"), ModelsDir: a.s("models-dir"),
	}, a.b("dry-run"), nil)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && a.s("models-dir") != "" && strings.Contains(err.Error(), "model catalog") {
			return emitIOError("submit", err)
		}
		return emitBlocked("submit", "submit", err.Error())
	}
	if a.b("dry-run") {
		var missing []string
		if res.Submission.HardwareClass == "unknown-hardware" || strings.EqualFold(strings.TrimSpace(res.Submission.HardwareLabel), "Unknown Hardware") {
			missing = append(missing, "hardware")
		}
		if res.Submission.Backend == "unknown" {
			missing = append(missing, "backend")
		}
		if len(missing) > 0 {
			_, _ = fmt.Fprintf(os.Stderr, "Warning: dry-run submission is missing metadata (%s): hardware_class=%q backend=%q\n",
				strings.Join(missing, ", "), res.Submission.HardwareClass, res.Submission.Backend)
		}
	}
	return emitOK("submit", pick(a.b("dry-run"), "previewed", cmp.Or(res.Outcome, res.Status, "submitted")), res)
}

func runFeedback(args []string) int {
	a, code := parseOpts("feedback", args, "category~="+community.FeedbackCategoryBug+" title~ body~ error-code~ attach-env:b=true dry-run:b screenshot:ss")
	if code >= 0 {
		return code
	}
	shots := a.ss("screenshot")
	for i, p := range shots {
		if shots[i] = strings.TrimSpace(p); shots[i] == "" {
			return emitArgumentError("feedback", "--screenshot path must not be empty")
		}
	}
	if c := checkArgs("feedback",
		argCheck{!community.IsValidFeedbackCategory(a.s("category")), "--category must be one of: bug, feature, model_request, other"},
		argCheck{a.s("title") == "", "--title is required"},
		argCheck{len(shots) > community.MaxFeedbackAttachments, fmt.Sprintf("too_many_screenshots: at most %d --screenshot flags allowed", community.MaxFeedbackAttachments)},
	); c >= 0 {
		return c
	}
	payload := community.FeedbackPayload{
		SchemaVersion: community.FeedbackSchemaVersion, Source: community.FeedbackSourceCLI,
		Category: a.s("category"), Title: a.s("title"), Description: a.s("body"), ErrorCode: a.s("error-code"),
	}
	if a.b("attach-env") {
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
	atts := make([]community.FeedbackAttachmentUpload, 0, len(shots))
	for i, p := range shots {
		att, err := community.LoadFeedbackAttachmentFile(p)
		if err != nil {
			return emitArgumentError("feedback", fmt.Sprintf("invalid --screenshot %q: %v", p, err))
		}
		if i > 0 {
			att.Filename = community.SanitizeFeedbackAttachmentFilename(filepath.Base(p), filepath.Ext(att.Filename), i)
		}
		atts = append(atts, att)
	}
	if a.b("dry-run") {
		if len(atts) == 0 {
			return emitOK("feedback", "previewed", payload)
		}
		pre := make([]map[string]any, len(atts))
		for i, att := range atts {
			m := map[string]any{"filename": att.Filename, "content_type": att.ContentType, "size_bytes": int64(len(att.Data))}
			if att.Width > 0 {
				m["width"] = att.Width
			}
			if att.Height > 0 {
				m["height"] = att.Height
			}
			pre[i] = m
		}
		return emitOK("feedback", "previewed", struct {
			community.FeedbackPayload
			Attachments []map[string]any `json:"attachments,omitempty"`
		}{payload, pre})
	}
	ctx, cancel := context.WithTimeout(context.Background(), pick(len(atts) > 0, 60*time.Second, 30*time.Second))
	defer cancel()
	if res, err := community.SubmitFeedback(ctx, payload, community.SubmitFeedbackOptions{Attachments: atts}); err != nil {
		return emitBlocked("feedback", "feedback", err.Error())
	} else {
		return emitOK("feedback", "created", res)
	}
}
