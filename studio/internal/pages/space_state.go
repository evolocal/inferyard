package pages

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
)

const (
	spaceTabSubmissions = 0
	spaceTabFeedback    = 1
)

type spaceConfirmAction int

const (
	spaceConfirmNone spaceConfirmAction = iota
	spaceConfirmWithdrawSubmission
	spaceConfirmDeleteSubmission
	spaceConfirmDeleteFeedback
)

type spaceUIState struct {
	tab               int
	loadedForUserID   string
	loading           bool
	loadErr           string
	profile           *community.UserProfile
	submissions       []community.MySubmission
	tickets           []community.MyFeedbackTicket
	highlightTicketID int64

	editingProfile   bool
	draftDisplayName string
	draftBio         string
	savingProfile    bool
	profileErr       string

	editSubID       int64
	draftSubVis     string
	draftSubNote    string
	savingSubID     int64
	subActionErr    string
	busySubID       int64
	busyTicketID    int64
	ticketActionErr string
	expandedDiag    map[int64]bool

	confirmKind spaceConfirmAction
	confirmID   int64
}

type publicUserUIState struct {
	login       string
	returnPage  string
	loading     bool
	loadedLogin string
	loadErr     string
	profile     *community.PublicUserProfile
	submissions []community.PublicSubmission
	query       string
	page        int
	avatarURL   string
	avatarBmp   *ui.Bitmap
	avatarBusy  bool
}

func (s *viewState) spaceScrollKey() string {
	if s.isViewingPublicUserFrom("space") {
		return "space/user"
	}
	if s.community.space.tab == spaceTabFeedback {
		return "space/feedback"
	}
	return "space/submissions"
}

func (s *viewState) resetSpaceState() {
	s.community.space = spaceUIState{}
}

func (s *viewState) openMySpace(tab int, highlightTicketID int64) {
	if tab != spaceTabSubmissions && tab != spaceTabFeedback {
		tab = spaceTabSubmissions
	}
	s.community.space.tab = tab
	s.community.space.highlightTicketID = highlightTicketID
	s.community.publicUser.login = ""
	s.navigateTo("space", "")
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	s.ensureSpaceLoaded(highlightTicketID > 0)
}

func (s *viewState) openPublicUserProfile(login, returnPage string) {
	trimmed := strings.TrimSpace(login)
	if trimmed == "" {
		return
	}
	if returnPage == "" {
		returnPage = canonicalPageID(s.selected)
	}
	pu := &s.community.publicUser
	changed := !strings.EqualFold(pu.login, trimmed)
	pu.login = trimmed
	pu.returnPage = returnPage
	if changed {
		pu.query = ""
		pu.page = 0
		pu.profile = nil
		pu.submissions = nil
		pu.loadErr = ""
		pu.loadedLogin = ""
		pu.avatarURL = ""
		pu.avatarBmp = nil
		pu.avatarBusy = false
	}
	if canonicalPageID(s.selected) != returnPage {
		s.navigateTo(returnPage, "")
	}
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	s.ensurePublicUserLoaded(false)
}

func (s *viewState) closePublicUserProfile() {
	s.community.publicUser.login = ""
	s.community.publicUser.returnPage = ""
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
}

func (s *viewState) ensureSpaceLoaded(force bool) {
	auth := s.ensureCommunityAuthLoaded()
	sp := &s.community.space
	if sp.expandedDiag == nil {
		sp.expandedDiag = map[int64]bool{}
	}
	if !auth.Authenticated {
		if sp.loadedForUserID != "" {
			s.resetSpaceState()
		}
		return
	}
	if sp.loading {
		return
	}
	if sp.loadedForUserID == auth.UserID && !force {
		return
	}
	if s.communityNetworkDisabled() {
		sp.loadedForUserID = auth.UserID
		return
	}
	sp.loading = true
	sp.loadErr = ""
	uid := auth.UserID
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		var (
			prof    *community.UserProfile
			subs    []community.MySubmission
			tickets []community.MyFeedbackTicket
			profErr error
			subErr  error
			tktErr  error
			wg      sync.WaitGroup
		)
		wg.Add(3)
		go func() {
			defer wg.Done()
			prof, profErr = community.EnsureAndFetchMyProfile(ctx, uid, nil)
		}()
		go func() {
			defer wg.Done()
			subs, subErr = community.FetchMySubmissions(ctx, uid, nil)
		}()
		go func() {
			defer wg.Done()
			tickets, tktErr = community.FetchMyFeedbackTickets(ctx, uid, nil)
		}()
		wg.Wait()

		firstErr := profErr
		if firstErr == nil {
			firstErr = subErr
		}
		if firstErr == nil {
			firstErr = tktErr
		}
		s.updateViewIfActive(func() {
			cur := &s.community.space
			cur.loading = false
			cur.loadedForUserID = uid
			if profErr == nil && prof != nil {
				cur.profile = prof
			}
			if subErr == nil {
				cur.submissions = subs
			}
			if tktErr == nil {
				cur.tickets = tickets
			}
			if firstErr != nil {
				cur.loadErr = firstErr.Error()
				if errors.Is(firstErr, community.ErrNotAuthenticated) || errors.Is(firstErr, community.ErrAccountChanged) {
					s.community.authLoaded = false
				}
			} else {
				cur.loadErr = ""
			}
		})
	}()
}

func (s *viewState) ensurePublicUserLoaded(force bool) {
	pu := &s.community.publicUser
	login := strings.TrimSpace(pu.login)
	if login == "" || pu.loading {
		return
	}
	if strings.EqualFold(pu.loadedLogin, login) && !force {
		return
	}
	if s.communityNetworkDisabled() {
		pu.loadedLogin = login
		return
	}
	pu.loading = true
	pu.loadErr = ""
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		var (
			prof    *community.PublicUserProfile
			subs    []community.PublicSubmission
			profErr error
			subErr  error
			wg      sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			prof, profErr = community.FetchPublicUserProfile(ctx, login, nil)
		}()
		go func() {
			defer wg.Done()
			subs, subErr = community.FetchPublicUserSubmissions(ctx, login, nil)
		}()
		wg.Wait()
		firstErr := profErr
		if firstErr == nil {
			firstErr = subErr
		}
		s.updateViewIfActive(func() {
			cur := &s.community.publicUser
			if !strings.EqualFold(cur.login, login) {
				return
			}
			cur.loading = false
			cur.loadedLogin = login
			if firstErr != nil {
				cur.loadErr = firstErr.Error()
				return
			}
			cur.loadErr = ""
			cur.profile = prof
			cur.submissions = subs
		})
	}()
}

func (s *viewState) saveMyProfile(c *ui.Context) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.savingProfile {
		return
	}
	sp.savingProfile = true
	sp.profileErr = ""
	uid := auth.UserID
	displayName, bio := sp.draftDisplayName, sp.draftBio
	savedMsg := tr(c, "community.space.toast.profile_saved")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		prof, err := community.UpdateMyProfile(ctx, uid, displayName, bio, nil)
		s.updateViewIfActive(func() {
			cur := &s.community.space
			cur.savingProfile = false
			if err != nil {
				cur.profileErr = err.Error()
				return
			}
			cur.profile = prof
			cur.editingProfile = false
			cur.profileErr = ""
			s.enqueueStatusToast(savedMsg)
		})
	}()
}

func (s *viewState) saveMySubmissionEdit(c *ui.Context) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.editSubID == 0 || sp.savingSubID != 0 {
		return
	}
	id := sp.editSubID
	vis, note := sp.draftSubVis, sp.draftSubNote
	sp.savingSubID = id
	sp.subActionErr = ""
	uid := auth.UserID
	savedMsg := tr(c, "community.space.toast.submission_updated")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		updated, err := community.UpdateMySubmission(ctx, uid, id, vis, note, nil)
		s.updateViewIfActive(func() {
			cur := &s.community.space
			cur.savingSubID = 0
			if err != nil {
				cur.subActionErr = err.Error()
				return
			}
			for i := range cur.submissions {
				if cur.submissions[i].ID == id && updated != nil {
					cur.submissions[i].Visibility = updated.Visibility
					cur.submissions[i].Note = updated.Note
					cur.submissions[i].NoteUpdatedAt = updated.NoteUpdatedAt
					if updated.Status != "" {
						cur.submissions[i].Status = updated.Status
					}
					break
				}
			}
			cur.editSubID = 0
			cur.subActionErr = ""
			s.enqueueStatusToast(savedMsg)
		})
	}()
}

func (s *viewState) executeWithdrawSubmission(c *ui.Context, id int64) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.busySubID != 0 {
		return
	}
	sp.busySubID = id
	sp.subActionErr = ""
	uid := auth.UserID
	okMsg := tr(c, "community.space.toast.submission_withdrawn")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		err := community.WithdrawMySubmission(ctx, uid, id, nil)
		s.updateViewIfActive(func() {
			cur := &s.community.space
			cur.busySubID = 0
			if err != nil {
				cur.subActionErr = err.Error()
				return
			}
			for i := range cur.submissions {
				if cur.submissions[i].ID == id {
					cur.submissions[i].Status = "withdrawn"
					break
				}
			}
			if cur.editSubID == id {
				cur.editSubID = 0
			}
			s.enqueueStatusToast(okMsg)
		})
	}()
}

func (s *viewState) executeDeleteSubmission(c *ui.Context, id int64) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.busySubID != 0 {
		return
	}
	sp.busySubID = id
	sp.subActionErr = ""
	uid := auth.UserID
	okMsg := tr(c, "community.space.toast.submission_deleted")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		err := community.DeleteMyWithdrawnSubmission(ctx, uid, id, nil)
		s.updateViewIfActive(func() {
			cur := &s.community.space
			cur.busySubID = 0
			if err != nil {
				cur.subActionErr = err.Error()
				return
			}
			filtered := cur.submissions[:0]
			for _, item := range cur.submissions {
				if item.ID != id {
					filtered = append(filtered, item)
				}
			}
			cur.submissions = filtered
			s.enqueueStatusToast(okMsg)
		})
	}()
}

func (s *viewState) executeCloseFeedbackTicket(c *ui.Context, id int64) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.busyTicketID != 0 {
		return
	}
	sp.busyTicketID = id
	sp.ticketActionErr = ""
	uid := auth.UserID
	okMsg := tr(c, "community.space.toast.feedback_closed")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		err := community.CloseMyFeedbackTicket(ctx, uid, id, nil)
		s.updateViewIfActive(func() {
			cur := &s.community.space
			cur.busyTicketID = 0
			if err != nil {
				cur.ticketActionErr = err.Error()
				return
			}
			for i := range cur.tickets {
				if cur.tickets[i].ID == id {
					cur.tickets[i].Status = "closed"
					break
				}
			}
			s.enqueueStatusToast(okMsg)
		})
	}()
}

func (s *viewState) executeDeleteFeedbackTicket(c *ui.Context, id int64) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.busyTicketID != 0 {
		return
	}
	sp.busyTicketID = id
	sp.ticketActionErr = ""
	uid := auth.UserID
	okMsg := tr(c, "community.space.toast.feedback_deleted")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		err := community.DeleteMyFeedbackTicket(ctx, uid, id, nil)
		s.updateViewIfActive(func() {
			cur := &s.community.space
			cur.busyTicketID = 0
			if err != nil {
				cur.ticketActionErr = err.Error()
				return
			}
			filtered := cur.tickets[:0]
			for _, item := range cur.tickets {
				if item.ID != id {
					filtered = append(filtered, item)
				}
			}
			cur.tickets = filtered
			s.enqueueStatusToast(okMsg)
		})
	}()
}
