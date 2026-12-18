package core

import (
	"inferyard/studio/internal/inferyard"
	"strings"
)

type cachedStudioReportMeta struct {
	summaryRuns    []ReportListRun
	runIDs         []string
	runSourcePaths []string
	evidenceRuns   []inferyard.StudioRun
	caseQualities  []map[string]string
}

type cachedStudioReportMetaEntry struct {
	size, modTime int64
	meta          cachedStudioReportMeta
}

type cachedStudioReport struct {
	size, modTime int64
	lastUsed      uint64
	report        inferyard.StudioReport
	meta          cachedStudioReportMeta
}

func extractStudioRunCaseQualities(run inferyard.StudioRun) map[string]string {
	if len(run.Requests) == 0 {
		return nil
	}
	out := make(map[string]string, len(run.Requests))
	for _, req := range run.Requests {
		cid := strings.TrimSpace(req.CaseID)
		if cid == "" || req.Quality == nil {
			continue
		}
		if q := strings.TrimSpace(*req.Quality); q != "" {
			out[cid] = q
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func buildStudioReportMeta(report inferyard.StudioReport) cachedStudioReportMeta {
	n := len(report.Runs)
	meta := cachedStudioReportMeta{
		summaryRuns:    make([]ReportListRun, n),
		runIDs:         make([]string, n),
		runSourcePaths: make([]string, n),
		evidenceRuns:   make([]inferyard.StudioRun, n),
		caseQualities:  make([]map[string]string, n),
	}
	for i, run := range report.Runs {
		meta.summaryRuns[i] = ReportListRunFromStudioRun(run)
		meta.runIDs[i] = run.Source.RunID
		meta.runSourcePaths[i] = run.Source.Path
		meta.evidenceRuns[i] = cloneStudioRunLight(run)
		meta.caseQualities[i] = extractStudioRunCaseQualities(run)
	}
	return meta
}

func (c *serviceCaches) putReportBodyLocked(cleanPath string, stored cachedStudioReport) {
	if c.reports == nil {
		c.reports = make(map[string]cachedStudioReport, maxCachedFullReports)
	}
	c.reportAccessSeq++
	stored.lastUsed = c.reportAccessSeq
	if _, exists := c.reports[cleanPath]; !exists && len(c.reports) >= maxCachedFullReports {
		var oldestKey string
		var oldestSeq uint64
		first := true
		for k, v := range c.reports {
			if first || v.lastUsed < oldestSeq {
				oldestKey, oldestSeq, first = k, v.lastUsed, false
			}
		}
		if !first {
			delete(c.reports, oldestKey)
		}
	}
	c.reports[cleanPath] = stored
}

func (c *serviceCaches) putReportMetaLocked(cleanPath string, size, modTime int64, meta cachedStudioReportMeta) {
	if c.reportMetas == nil {
		c.reportMetas = map[string]cachedStudioReportMetaEntry{}
	} else if len(c.reportMetas) >= maxCachedReportMetas {
		clear(c.reportMetas)
	}
	c.reportMetas[cleanPath] = cachedStudioReportMetaEntry{size: size, modTime: modTime, meta: meta}
}
