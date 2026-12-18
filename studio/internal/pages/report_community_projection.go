package pages

import (
	"path/filepath"
	"strings"

	"inferyard/internal/community"
	"inferyard/studio/internal/core"
)

func (s *viewState) resolveLocalRunDirForReport(ref string, run core.ReportRun) string {
	if _, _, remote := remoteReportReferenceParts(ref); remote || run.Diagnostic {
		return ""
	}
	dir := strings.TrimSpace(run.Source.Path)
	if dir == "" || filepath.IsAbs(dir) {
		return cleanMatchPath(dir)
	}
	if !filepath.IsLocal(dir) {
		return ""
	}
	if !filepath.IsAbs(ref) {
		if s.service == nil {
			return ""
		}
		path, err := s.service.ReportFile(ref + "/studio.json")
		if err != nil {
			return ""
		}
		ref = filepath.Dir(path)
	}
	resolved, err := core.Resolve(ref, dir)
	if err != nil {
		return ""
	}
	return resolved
}

func resolveCatalogBindingForRun(candidates []string) (string, string) {
	artID, binding, _ := community.ResolveCatalogBinding(candidates, "", "")
	return artID, binding
}

func buildSubmissionFromReportRun(runDir string, run core.ReportRun, visibility, note string) (community.SubmissionPayload, error) {
	in := community.StudioRunInputFromReportRun(run)
	if visibility != "anonymous" {
		visibility = "public"
	}
	return community.ProjectStudioRun(runDir, in, community.ProjectOptions{
		Visibility:   visibility,
		Note:         note,
		TruncateNote: true,
	})
}
