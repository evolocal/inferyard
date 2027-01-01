package core

import (
	"cmp"
	"path"
	"slices"
	"strings"

	"inferyard/internal/engine"
	"inferyard/studio/internal/inferyard"
)

func urlEvalDownloadMatchesFamily(d DownloadTask, family string) bool {
	want := strings.ToLower(strings.TrimSpace(family))
	if want == "" || terminal(d.State) {
		return false
	}
	if want == inferyard.PolystrataFamily && d.Kind == inferyard.PolystrataFamily {
		return true
	}
	if want == inferyard.StrataFamily && d.Kind == ManagedStrataInstallMode {
		return true
	}
	if d.Kind != "engine" && d.Kind != "engine_update" {
		return false
	}
	hay := strings.ToLower(strings.Join([]string{d.DisplayName, d.OutName, d.RequestedSourceUrl, d.SourceUrl}, " "))
	if want == inferyard.StrataFamily && (strings.Contains(hay, "polystrata") || strings.Contains(hay, "strata-poly")) {
		return false
	}
	tokens := []string{want}
	if drv, ok := engine.Lookup(want); ok {
		for _, raw := range append(drv.Aliases(), drv.Meta().DisplayName, drv.Protocol().ServeBinaryHint) {
			if tok := strings.ToLower(strings.TrimSpace(raw)); tok != "" {
				tokens = append(tokens, tok)
			}
		}
	}
	return slices.ContainsFunc(tokens, func(tok string) bool { return strings.Contains(hay, tok) })
}

func (s *Service) startURLEvalManagedSetup(fam EngineFamilyCatalog, rel EngineRelease, build EnginePlatformBuild) (DownloadTask, *ApiError) {
	switch fam.ID {
	case inferyard.PolystrataFamily:
		req := PolystrataSetupRequest{
			EngineOnly:     true,
			DisplayVersion: strings.TrimSpace(rel.Version),
			Backend:        pickStr(strings.HasPrefix(build.Platform, "darwin/"), "metal", "cuda"),
		}
		for _, a := range build.Artifacts {
			if a.Role == "source" {
				req.Source = cmp.Or(req.Source, strings.TrimSpace(a.URL))
			}
			if a.Role == "engine" && req.PrebuiltSource == "" {
				req.PrebuiltSource, req.PrebuiltSHA256 = strings.TrimSpace(a.URL), strings.TrimSpace(a.SHA256)
			}
		}
		return s.CreatePolystrataSetup(req)
	case inferyard.StrataFamily:
		req := StrataSetupRequest{DisplayVersion: strings.TrimSpace(rel.Version)}
		for _, a := range build.Artifacts {
			if a.Role == "engine" {
				req.TerminalURL, req.TerminalSHA256 = strings.TrimSpace(a.URL), strings.TrimSpace(a.SHA256)
			}
			if dir, _ := path.Split(strings.TrimSpace(a.URL)); a.Role == "update_feed" && dir != "" {
				req.FeedURL = strings.TrimSuffix(dir, "/")
			}
		}
		return s.CreateStrataSetup(req, nil)
	default:
		return DownloadTask{}, Err("not_found")
	}
}
