package pages

import (
	"slices"
	"strconv"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func errorMatchesCodeOrLimitation(e *core.ApiError, code string) bool {
	return e != nil && (e.Code == code || slices.Contains(e.Limitations, code))
}

func appendStructuredErrorExtraLines(e *core.ApiError, add func(string)) {
	if e == nil || add == nil {
		return
	}
	if errorMatchesCodeOrLimitation(e, "model_context_unsupported") {
		if reqCtx, okR := detailInt64(e.Details, "requested_context_size"); okR && reqCtx > 0 {
			if maxCtx, okM := detailInt64(e.Details, "max_context_size"); okM && maxCtx > 0 {
				add(l10n.TRf("err.model_context_unsupported_detail", "requested", strconv.FormatInt(reqCtx, 10), "max", strconv.FormatInt(maxCtx, 10)))
			}
		}
	}
	if errorMatchesCodeOrLimitation(e, "insufficient_disk_space") {
		if reqBytes, okR := detailInt64(e.Details, "required_bytes"); okR && reqBytes > 0 {
			if availBytes, okA := detailInt64(e.Details, "available_bytes"); okA && availBytes >= 0 {
				add(l10n.TRf("err.insufficient_disk_space_detail", "required", formatDownloadBytes(reqBytes), "available", formatDownloadBytes(availBytes)))
			}
		}
	}
}
