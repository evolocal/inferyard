package pages

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
)

type leaderboardUIState struct {
	tab            int
	filters        leaderboardFilters
	filtersInited  bool
	page           int
	expandedGroups map[string]bool

	officialLoaded bool
	officialRows   []leaderboardRow
	metaIdx        map[string]leaderboardArtifactMeta

	publicLoaded    bool
	publicFetching  bool
	publicError     string
	aggregates      []community.AggregateEntry
	submissions     []community.PublicSubmission
	aggregateTotal  int
	submissionTotal int

	pelicanLoaded   bool
	pelicanFetching bool
	pelicanError    string
	pelicanQuery    string
	pelicanRows     []community.PublicSVGEntry
	pelicanTotal    int
	pelicanHasTotal bool
	pelicanSVGCache map[string]*ui.SVG

	lightboxOpen      bool
	lightboxItem      *community.PublicSVGEntry
	lightboxStage     svgStageView
	lightboxStageKey  string
	lightboxStageFail bool
}

func (s *viewState) communityNetworkDisabled() bool {
	envURL := strings.TrimSpace(os.Getenv("INFERYARD_SUPABASE_URL"))
	if envURL == "off" || envURL == "disabled" {
		return true
	}
	// Avoid hitting production Supabase during headless unit tests unless an explicit URL is configured.
	return s.win == nil && envURL == ""
}

func (s *viewState) ensureLeaderboardInited() *leaderboardUIState {
	lb := &s.community.leaderboard
	if !lb.filtersInited {
		lb.filters = defaultLeaderboardFilters()
		lb.filtersInited = true
	}
	if lb.expandedGroups == nil {
		lb.expandedGroups = map[string]bool{}
	}
	if lb.pelicanSVGCache == nil {
		lb.pelicanSVGCache = map[string]*ui.SVG{}
	}
	if !lb.officialLoaded {
		lb.officialRows, lb.metaIdx = loadOfficialLeaderboardData()
		lb.officialLoaded = true
	}
	return lb
}

func (s *viewState) openLeaderboard(tab int) {
	enter := func() {
		lb := s.ensureLeaderboardInited()
		if tab >= leaderboardTabOfficial && tab <= leaderboardTabPelican {
			lb.tab = tab
		}
		lb.page = 0
		s.clearPublicUserState()
		s.navigateToNow("leaderboard", "")
		s.pageScroll().ScrollTo(0, 0, ui.Animation{})
		if lb.tab == leaderboardTabPelican {
			s.ensurePelicanLoaded(false)
		} else if lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions {
			s.ensureLeaderboardPublicLoaded(false)
		}
	}
	if !s.guardLeaveSettings("leaderboard", enter) {
		enter()
	}
}

func (s *viewState) openLeaderboardForArtifact(artifactID string) {
	enter := func() {
		lb := s.ensureLeaderboardInited()
		lb.tab = leaderboardTabAggregates
		lb.filters = defaultLeaderboardFilters()
		lb.filters.Query = strings.TrimSpace(artifactID)
		lb.page = 0
		s.clearPublicUserState()
		s.navigateToNow("leaderboard", "")
		s.pageScroll().ScrollTo(0, 0, ui.Animation{})
		s.ensureLeaderboardPublicLoaded(false)
	}
	if !s.guardLeaveSettings("leaderboard", enter) {
		enter()
	}
}

func (s *viewState) ensureLeaderboardPublicLoaded(force bool) {
	lb := s.ensureLeaderboardInited()
	if lb.publicFetching {
		return
	}
	if lb.publicLoaded && !force {
		return
	}
	if s.communityNetworkDisabled() {
		if !lb.publicLoaded {
			lb.aggregates = community.LoadCachedPublicBenchmarksAggregates()
			lb.publicLoaded = true
		}
		return
	}
	if !lb.publicLoaded && len(lb.aggregates) == 0 {
		lb.aggregates = community.LoadCachedPublicBenchmarksAggregates()
	}
	lb.publicFetching = true
	lb.publicError = ""
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		res, err := community.FetchPublicBenchmarks(ctx, nil)
		s.updateViewIfActive(func() {
			cur := s.ensureLeaderboardInited()
			cur.publicFetching = false
			cur.publicLoaded = true
			if err != nil {
				cur.publicError = err.Error()
				return
			}
			cur.publicError = ""
			cur.aggregates = res.Aggregates
			cur.submissions = res.Submissions
			cur.aggregateTotal = res.AggregateTotal
			cur.submissionTotal = res.SubmissionTotal
			s.community.aggregates = res.Aggregates
			s.community.aggregatesLoaded = true
			s.community.aggregatesFetched = true
		})
	}()
}

func (s *viewState) ensurePelicanLoaded(force bool) {
	lb := s.ensureLeaderboardInited()
	if lb.pelicanFetching {
		return
	}
	if lb.pelicanLoaded && !force {
		return
	}
	s.loadPelicanSVGs(true)
}

func (s *viewState) loadPelicanSVGs(reset bool) {
	lb := s.ensureLeaderboardInited()
	if lb.pelicanFetching {
		return
	}
	if s.communityNetworkDisabled() {
		lb.pelicanLoaded = true
		return
	}
	from := 0
	if !reset {
		from = len(lb.pelicanRows)
	}
	to := from + pelicanPageSize - 1
	lb.pelicanFetching = true
	lb.pelicanError = ""
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		res, err := community.FetchPublicBenchmarkSVGs(ctx, from, to, nil)
		s.updateViewIfActive(func() {
			cur := s.ensureLeaderboardInited()
			cur.pelicanFetching = false
			cur.pelicanLoaded = true
			if err != nil {
				cur.pelicanError = err.Error()
				return
			}
			cur.pelicanError = ""
			if reset {
				cur.pelicanRows = res.Rows
				cur.pelicanSVGCache = map[string]*ui.SVG{}
			} else {
				cur.pelicanRows = append(cur.pelicanRows, res.Rows...)
			}
			if res.HasTotal {
				cur.pelicanTotal = res.Total
				cur.pelicanHasTotal = true
			}
		})
	}()
}

func (s *viewState) openPelicanLightbox(item community.PublicSVGEntry) {
	lb := s.ensureLeaderboardInited()
	cp := item
	lb.lightboxItem = &cp
	lb.lightboxOpen = true
}

func (s *viewState) releasePelicanSVGStage() {
	lb := &s.community.leaderboard
	if lb.lightboxStage != nil {
		lb.lightboxStage.destroy()
		lb.lightboxStage = nil
	}
	lb.lightboxStageKey = ""
	lb.lightboxStageFail = false
}

func (s *viewState) ensurePelicanLightboxStage(svg string) bool {
	lb := s.ensureLeaderboardInited()
	if strings.TrimSpace(svg) == "" {
		s.releasePelicanSVGStage()
		return false
	}
	if lb.lightboxStage != nil && lb.lightboxStageKey == svg {
		return true
	}
	doc, ok := buildSVGPreviewHTML(svg)
	if !ok {
		s.releasePelicanSVGStage()
		return false
	}
	if lb.lightboxStage == nil && !lb.lightboxStageFail {
		stage, err := s.createSVGStage()
		if err != nil {
			lb.lightboxStageFail = true
			return false
		}
		lb.lightboxStage, lb.lightboxStageKey = stage, ""
	}
	if lb.lightboxStage == nil {
		return false
	}
	if lb.lightboxStageKey != svg {
		lb.lightboxStage.loadHTML(doc)
		lb.lightboxStageKey = svg
	}
	return true
}

func (lb *leaderboardUIState) cachedPelicanSVG(entry community.PublicSVGEntry) *ui.SVG {
	key := fmt.Sprintf("%d:%s", entry.SubmissionID, entry.CaseID)
	if parsed, exists := lb.pelicanSVGCache[key]; exists {
		return parsed
	}
	normalized, ok := ensureSVGNamespace(entry.SVG)
	if !ok {
		lb.pelicanSVGCache[key] = nil
		return nil
	}
	parsed := safeParseSVG([]byte(normalized))
	lb.pelicanSVGCache[key] = parsed
	return parsed
}

func safeParseSVG(raw []byte) (res *ui.SVG) {
	defer func() {
		if recover() != nil {
			res = nil
		}
	}()
	svg, err := ui.ParseSVG(raw)
	if err != nil {
		return nil
	}
	return svg
}

func (s *viewState) leaderboardScrollKey() string {
	if s.isViewingPublicUserFrom("leaderboard") {
		return "leaderboard/user"
	}
	return fmt.Sprintf("leaderboard/%d", s.community.leaderboard.tab)
}

func (s *viewState) activeLeaderboardRows() []leaderboardRow {
	lb := s.ensureLeaderboardInited()
	hw := buildHardwareIndex(lb.officialRows, lb.submissions, lb.aggregates)
	switch lb.tab {
	case leaderboardTabAggregates:
		rows := make([]leaderboardRow, 0, len(lb.aggregates))
		for _, agg := range lb.aggregates {
			if agg.Suite == community.SVGSuite {
				continue
			}
			rows = append(rows, aggregateToLeaderboardRow(agg, lb.metaIdx, hw))
		}
		return rows
	case leaderboardTabSubmissions:
		rows := make([]leaderboardRow, 0, len(lb.submissions))
		for _, sub := range lb.submissions {
			if sub.Suite == community.SVGSuite {
				continue
			}
			rows = append(rows, submissionToLeaderboardRow(sub, lb.metaIdx, hw))
		}
		return rows
	default:
		return lb.officialRows
	}
}
