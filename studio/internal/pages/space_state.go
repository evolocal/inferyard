package pages

import (
	"context"
	"errors"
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
	epoch             uint64
	loadGen           uint64
	ownerUserID       string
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

	editSubID              int64
	draftSubVis            string
	draftSubNote           string
	savingSubID            int64
	subActionErr           string
	busySubID              int64
	busyTicketID           int64
	ticketActionErr        string
	expandedDiag           map[int64]bool
	loadedAttachments      map[int64]bool
	loadedAttachmentsOrder []int64
	attachmentCache        map[string]*spaceAttachmentCacheEntry
	attachmentCacheOrder   []string
	attachmentUseSeq       uint64
	attachmentInFlight     int
	attachmentQueue        []string
	attachmentQueued       map[string]bool

	confirmKind spaceConfirmAction
	confirmID   int64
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
	nextEpoch := s.community.space.epoch + 1
	s.community.space = spaceUIState{epoch: nextEpoch}
	if s.imageLightbox.open && !s.imageLightbox.fromDraft {
		s.closeImageLightbox()
	}
}

func (s *viewState) invalidateSpaceCache(userID string) {
	sp := &s.community.space
	if userID == "" || sp.ownerUserID == "" || sp.ownerUserID == userID {
		sp.loadedForUserID = ""
		sp.loadGen++
		sp.loading = false
	}
}

func (s *viewState) spaceStateMatches(uid string, epoch uint64) bool {
	auth := s.ensureCommunityAuthLoaded()
	return auth.Authenticated && auth.UserID == uid && s.community.space.epoch == epoch
}

func (s *viewState) openMySpace(tab int, highlightTicketID int64) {
	if tab != spaceTabSubmissions && tab != spaceTabFeedback {
		tab = spaceTabSubmissions
	}
	enter := func() {
		s.ensureCommunityAuthLoaded()
		s.community.space.tab = tab
		s.community.space.highlightTicketID = highlightTicketID
		s.clearPublicUserState()
		s.navigateToNow("space", "")
		s.pageScroll().ScrollTo(0, 0, ui.Animation{})
		s.ensureSpaceLoaded(highlightTicketID > 0)
	}
	if !s.guardLeaveSettings("space", enter) {
		enter()
	}
}

func (s *viewState) ensureSpaceLoaded(force bool) {
	auth := s.ensureCommunityAuthLoaded()
	sp := &s.community.space
	if !auth.Authenticated {
		if sp.ownerUserID != "" {
			s.resetFeedbackForAuthChange()
		}
		if sp.ownerUserID != "" || sp.loadedForUserID != "" || sp.loading {
			s.resetSpaceState()
		}
		return
	}
	if sp.ownerUserID != "" && sp.ownerUserID != auth.UserID {
		tab := sp.tab
		highlight := sp.highlightTicketID
		s.resetSpaceState()
		s.resetFeedbackForAuthChange()
		sp = &s.community.space
		sp.tab = tab
		sp.highlightTicketID = highlight
	}
	if sp.expandedDiag == nil {
		sp.expandedDiag = map[int64]bool{}
	}
	if sp.loading && sp.ownerUserID == auth.UserID {
		return
	}
	if sp.loadedForUserID == auth.UserID && !force {
		return
	}
	sp.ownerUserID = auth.UserID
	if s.communityNetworkDisabled() {
		sp.loadedForUserID = auth.UserID
		return
	}
	sp.loadGen++
	loadGen := sp.loadGen
	sp.loading = true
	sp.loadErr = ""
	uid := auth.UserID
	epoch := sp.epoch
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
			if !s.spaceStateMatches(uid, epoch) || s.community.space.loadGen != loadGen {
				return
			}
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
					s.resetSpaceState()
					s.resetFeedbackForAuthChange()
				}
			} else {
				cur.loadErr = ""
			}
		})
	}()
}

func (s *viewState) saveMyProfile() {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.savingProfile || sp.profile == nil || sp.ownerUserID != auth.UserID {
		return
	}
	sp.savingProfile = true
	sp.profileErr = ""
	uid := auth.UserID
	epoch := sp.epoch
	displayName, bio := sp.draftDisplayName, sp.draftBio
	savedMsg := tr("community.space.toast.profile_saved")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		prof, err := community.UpdateMyProfile(ctx, uid, displayName, bio, nil)
		s.updateViewIfActive(func() {
			if !s.spaceStateMatches(uid, epoch) {
				return
			}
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

func (s *viewState) saveMySubmissionEdit() {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.editSubID == 0 || sp.savingSubID != 0 || sp.ownerUserID != auth.UserID {
		return
	}
	id := sp.editSubID
	vis, note := sp.draftSubVis, sp.draftSubNote
	sp.savingSubID = id
	sp.subActionErr = ""
	uid := auth.UserID
	epoch := sp.epoch
	savedMsg := tr("community.space.toast.submission_updated")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		updated, err := community.UpdateMySubmission(ctx, uid, id, vis, note, nil)
		s.updateViewIfActive(func() {
			if !s.spaceStateMatches(uid, epoch) {
				return
			}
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

func (s *viewState) executeWithdrawSubmission(id int64) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.busySubID != 0 || sp.ownerUserID != auth.UserID {
		return
	}
	sp.busySubID = id
	sp.subActionErr = ""
	uid := auth.UserID
	epoch := sp.epoch
	okMsg := tr("community.space.toast.submission_withdrawn")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		err := community.WithdrawMySubmission(ctx, uid, id, nil)
		s.updateViewIfActive(func() {
			if !s.spaceStateMatches(uid, epoch) {
				return
			}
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

func (s *viewState) executeDeleteSubmission(id int64) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.busySubID != 0 || sp.ownerUserID != auth.UserID {
		return
	}
	sp.busySubID = id
	sp.subActionErr = ""
	uid := auth.UserID
	epoch := sp.epoch
	okMsg := tr("community.space.toast.submission_deleted")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		err := community.DeleteMyWithdrawnSubmission(ctx, uid, id, nil)
		s.updateViewIfActive(func() {
			if !s.spaceStateMatches(uid, epoch) {
				return
			}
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

func (s *viewState) executeCloseFeedbackTicket(id int64) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.busyTicketID != 0 || sp.ownerUserID != auth.UserID {
		return
	}
	sp.busyTicketID = id
	sp.ticketActionErr = ""
	uid := auth.UserID
	epoch := sp.epoch
	okMsg := tr("community.space.toast.feedback_closed")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		err := community.CloseMyFeedbackTicket(ctx, uid, id, nil)
		s.updateViewIfActive(func() {
			if !s.spaceStateMatches(uid, epoch) {
				return
			}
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

func (s *viewState) executeDeleteFeedbackTicket(id int64) {
	sp := &s.community.space
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || sp.busyTicketID != 0 || sp.ownerUserID != auth.UserID {
		return
	}
	sp.busyTicketID = id
	sp.ticketActionErr = ""
	uid := auth.UserID
	epoch := sp.epoch
	okMsg := tr("community.space.toast.feedback_deleted")
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		err := community.DeleteMyFeedbackTicket(ctx, uid, id, nil)
		s.updateViewIfActive(func() {
			if !s.spaceStateMatches(uid, epoch) {
				return
			}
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
				} else {
					delete(cur.loadedAttachments, id)
					for _, att := range item.Attachments {
						deleteSpaceAttachmentCacheKey(cur, att.Path)
					}
				}
			}
			cur.tickets = filtered
			s.enqueueStatusToast(okMsg)
		})
	}()
}
