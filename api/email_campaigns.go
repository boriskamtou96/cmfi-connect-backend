package api

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/brevo"
	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/mails"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/token"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// The campaigns: an email an admin writes, sent only to the members who said
// yes to the news. The free plan sends 300 emails a day, all together: a
// campaign leaves in batches, a day apart, and never takes the room of the
// automatic emails.

const (
	maxCampaignLine   = 150
	maxCampaignBody   = 10000
	maxCampaignButton = 40
	maxCampaignURL    = 2000
	// no batch smaller than this, unless it is the last one
	smallestBatch = 50
	// after a refusal of Brevo, before trying the campaigns again
	campaignRetry = time.Hour
)

// ----- what the admins see -----

// GET /v1/admin/emails/overview: whether the emails leave, who can receive
// them, the room left today, and what became of the automatic ones.
func (s *Server) emailsOverview(c *gin.Context) {
	type automatic struct {
		Kind      string `json:"kind"`
		Sent      int32  `json:"sent"`
		Delivered int32  `json:"delivered"`
		Bounced   int32  `json:"bounced"`
		Pending   int32  `json:"pending"`
	}
	reach, err := s.store.CountEmailReach(c)
	if err != nil {
		internalServerError(c, err)
		return
	}
	now := time.Now()
	_, sent, err := s.emailRoom(c, now)
	if err != nil {
		internalServerError(c, err)
		return
	}
	waiting, err := s.store.CountPendingEmails(c)
	if err != nil {
		internalServerError(c, err)
		return
	}
	stats, err := s.store.ListEmailKindStats(c, now.AddDate(0, 0, -30))
	if err != nil {
		internalServerError(c, err)
		return
	}
	kinds := make([]automatic, len(stats))
	for i, row := range stats {
		kinds[i] = automatic(row)
	}
	apiResponse(c, http.StatusOK, gin.H{
		// false: no key of Brevo on this server
		"enabled": s.brevo != nil,
		// a test server: only a few addresses receive the emails
		"restricted": len(s.config.Email.OnlyTo) > 0,
		"reach":      reach,
		"day": gin.H{
			"limit": s.config.Email.DailyLimit, "campaign_limit": s.config.Email.CampaignDaily,
			"automatic": sent.Automatic, "campaigns": sent.Campaigns, "waiting": waiting,
		},
		"automatic": kinds,
	})
}

// subscribers: the members who said yes, and those of them in [filter].
func (s *Server) subscribers(ctx context.Context, filter audienceFilter) ([]db.ListAudienceMembersRow, []int64, error) {
	rows, err := s.store.ListEmailSubscribers(ctx)
	if err != nil {
		return nil, nil, err
	}
	members, ids := make([]db.ListAudienceMembersRow, len(rows)), []int64{}
	wanted := filter.places()
	for i, row := range rows {
		members[i] = db.ListAudienceMembersRow(row)
		if matches(memberPlaces(members[i]), wanted, -1) {
			ids = append(ids, row.ID)
		}
	}
	return members, ids, nil
}

type emailAudienceResponse struct {
	Recipients int `json:"recipients"`
	// how many days the sending takes
	Days       int             `json:"days"`
	Countries  []audienceValue `json:"countries"`
	Cities     []audienceValue `json:"cities"`
	Churches   []audienceValue `json:"churches"`
	Assemblies []audienceValue `json:"assemblies"`
}

// GET /v1/admin/emails/audience?country=&city=&church=&assembly=: how many
// members who said yes the filters reach, and the values each can take.
func (s *Server) emailAudience(c *gin.Context) {
	var filter audienceFilter
	if err := c.ShouldBindQuery(&filter); err != nil {
		badRequestError(c, err)
		return
	}
	filter = filter.trimmed()
	members, ids, err := s.subscribers(c, filter)
	if err != nil {
		internalServerError(c, err)
		return
	}
	wanted, daily := filter.places(), max(s.config.Email.CampaignDaily, 1)
	apiResponse(c, http.StatusOK, emailAudienceResponse{
		Recipients: len(ids),
		Days:       (len(ids) + daily - 1) / daily,
		Countries:  valuesOf(members, wanted, placeCountry),
		Cities:     valuesOf(members, wanted, placeCity),
		Churches:   valuesOf(members, wanted, placeChurch),
		Assemblies: valuesOf(members, wanted, placeAssembly),
	})
}

// ----- the previews -----

type emailPreviewResponse struct {
	Subject string `json:"subject"`
	HTML    string `json:"html"`
}

type emailSample struct {
	kind string
	data mails.Data
}

// emailSamples: each automatic email, with made-up figures.
func emailSamples(now time.Time) map[string]emailSample {
	nextYear, soon := now.AddDate(1, 0, 0), now.Add(endingNotice)
	// a Friday to come, at 4 PM
	friday := now.AddDate(0, 0, 14+int(time.Friday-now.Weekday()))
	start := time.Date(friday.Year(), friday.Month(), friday.Day(), 16, 0, 0, 0, friday.Location())
	convention := &mails.Event{ID: 1, Title: "Convention", StartsAt: start, EndsAt: start.AddDate(0, 0, 2), City: "Yaoundé"}
	return map[string]emailSample{
		"welcome":        {mails.Welcome, mails.Data{}},
		"premium":        {mails.Premium, mails.Data{Plan: "yearly", Until: &nextYear, Amount: 15000, Currency: "XAF", Reference: "4F2A9C1B", At: &now}},
		"premium_trial":  {mails.Premium, mails.Data{Plan: "yearly", Until: &nextYear, Trial: true, Store: "App Store"}},
		"donation":       {mails.Receipt, mails.Data{Amount: 5000, Currency: "XAF", Reference: "4F2A9C1B", At: &now}},
		"event":          {mails.Receipt, mails.Data{EventID: 1, Event: "Convention", People: 2, Amount: 10000, Currency: "XAF", Reference: "4F2A9C1B", At: &now, Ticket: convention}},
		"premium_ending": {mails.PremiumEnding, mails.Data{Until: &soon}},
		"password":       {mails.Password, mails.Data{At: &now}},
	}
}

// GET /v1/admin/emails/preview?kind=&language=: an automatic email as the
// admin would receive it.
func (s *Server) previewAutomaticEmail(c *gin.Context) {
	sample, ok := emailSamples(time.Now())[c.Query("kind")]
	if !ok {
		resourceNotFoundError(c, "Email")
		return
	}
	admin, err := s.store.GetEmailRecipient(c, c.MustGet(authorizationPayloadKey).(*token.Payload).ID)
	if err != nil {
		internalServerError(c, err)
		return
	}
	language := mails.LanguageOf(c.Query("language"))
	rendered, err := mails.Render(s.mailSite(), sample.kind, mails.Member{
		FirstName: admin.FirstName, LastName: admin.LastName, Username: admin.Username, Language: language,
		NewsURL: s.mailSite().Page(language, "/news"),
	}, sample.data)
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, emailPreviewResponse{Subject: rendered.Subject, HTML: rendered.HTML})
}

// ----- writing a campaign -----

type emailCampaignRequest struct {
	// letter (without it), event, news
	Template string `json:"template"`
	// the event of an 'event' campaign: its dates, its program, its poster
	EventID int64 `json:"event_id"`
	// what a 'news' campaign shows, in this order
	TeachingIDs []int64        `json:"teaching_ids"`
	EventIDs    []int64        `json:"event_ids"`
	Subject     string         `json:"subject"`
	Preview     string         `json:"preview"`
	Title       string         `json:"title"`
	Body        string         `json:"body"`
	ButtonLabel string         `json:"button_label"`
	ButtonURL   string         `json:"button_url"`
	ImageID     int64          `json:"image_id"`
	Language    string         `json:"language"`
	Audience    audienceFilter `json:"audience"`
}

// oneLine: a line typed with several becomes one.
func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

func (r emailCampaignRequest) cleaned() emailCampaignRequest {
	r.Subject, r.Preview, r.Title = oneLine(r.Subject), oneLine(r.Preview), oneLine(r.Title)
	r.Body, r.ButtonLabel, r.ButtonURL = strings.TrimSpace(r.Body), oneLine(r.ButtonLabel), strings.TrimSpace(r.ButtonURL)
	r.Language, r.Audience = cmp.Or(r.Language, mails.Languages[0]), r.Audience.trimmed()
	r.Template = cmp.Or(r.Template, mails.Letter)
	// what another model chose is forgotten
	if r.Template != mails.EventNews {
		r.EventID = 0
	}
	if r.Template != mails.News {
		r.TeachingIDs, r.EventIDs = nil, nil
	}
	r.TeachingIDs, r.EventIDs = eachOnce(r.TeachingIDs), eachOnce(r.EventIDs)
	return r
}

// eachOnce: [ids] in their order, without the repeated ones; never nil.
func eachOnce(ids []int64) []int64 {
	kept := []int64{}
	for _, id := range ids {
		if !slices.Contains(kept, id) {
			kept = append(kept, id)
		}
	}
	return kept
}

func (r emailCampaignRequest) check() error {
	if !slices.Contains(mails.Templates, r.Template) {
		return fmt.Errorf("template: one of %s", strings.Join(mails.Templates, ", "))
	}
	ofEvent := r.Template == mails.EventNews
	if ofEvent && r.EventID == 0 {
		return errors.New("event_id is required")
	}
	if len(r.TeachingIDs) > mails.MaxTeachings || len(r.EventIDs) > mails.MaxEvents {
		return fmt.Errorf("%d teachings and %d events at most", mails.MaxTeachings, mails.MaxEvents)
	}
	for _, line := range []struct {
		name, text string
		limit      int
		required   bool
	}{
		{"subject", r.Subject, maxCampaignLine, true},
		{"preview", r.Preview, maxCampaignLine, false},
		// without it, the title of the event
		{"title", r.Title, maxCampaignLine, !ofEvent},
		{"body", r.Body, maxCampaignBody, true},
		{"button_label", r.ButtonLabel, maxCampaignButton, false},
		{"button_url", r.ButtonURL, maxCampaignURL, false},
	} {
		if line.required && line.text == "" {
			return fmt.Errorf("%s is required", line.name)
		}
		if utf8.RuneCountInString(line.text) > line.limit {
			return fmt.Errorf("%s: %d characters at most", line.name, line.limit)
		}
	}
	// what is missing leads to the event
	if !ofEvent && (r.ButtonLabel == "") != (r.ButtonURL == "") {
		return errors.New("a button needs its label and its address")
	}
	if r.ButtonURL != "" {
		address, err := url.Parse(r.ButtonURL)
		if err != nil || (address.Scheme != "https" && address.Scheme != "http") || address.Host == "" {
			return errors.New("button_url: a web address (https://…)")
		}
	}
	if !slices.Contains(mails.Languages, r.Language) {
		return fmt.Errorf("language: one of %s", strings.Join(mails.Languages, ", "))
	}
	return nil
}

// chosen checks what the campaign shows of the app: published, still there.
// An event gives its title to a campaign without one. The error of an unknown
// one is a [unknownChoice].
func (s *Server) chosen(ctx context.Context, r *emailCampaignRequest) error {
	events := r.EventIDs
	if r.Template == mails.EventNews {
		events = []int64{r.EventID}
	}
	for _, id := range events {
		event, err := s.store.GetEvent(ctx, id)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && event.Status != "published") {
			return unknownChoice{fmt.Sprintf("event %d is not published", id)}
		}
		if err != nil {
			return err
		}
		if r.Template == mails.EventNews {
			r.Title = cmp.Or(r.Title, oneLine(event.Title))
		}
	}
	for _, id := range r.TeachingIDs {
		teaching, err := s.store.GetTeaching(ctx, id)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !teaching.Published) {
			return unknownChoice{fmt.Sprintf("teaching %d is not published", id)}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type unknownChoice struct{ reason string }

func (u unknownChoice) Error() string { return u.reason }

// readCampaign reads and checks what an admin wrote; answers itself when it
// is not right. An image is one of the media, not a PDF.
func (s *Server) readCampaign(c *gin.Context) (emailCampaignRequest, bool) {
	var req emailCampaignRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequestError(c, err)
		return req, false
	}
	req = req.cleaned()
	if err := req.check(); err != nil {
		badRequestError(c, err)
		return req, false
	}
	if req.ImageID != 0 {
		rows, err := s.store.ListMediaByIDs(c, []int64{req.ImageID})
		if err != nil {
			internalServerError(c, err)
			return req, false
		}
		if len(rows) == 0 || !strings.HasPrefix(rows[0].ContentType, "image/") {
			badRequestError(c, fmt.Errorf("unknown image %d", req.ImageID))
			return req, false
		}
	}
	if err := s.chosen(c, &req); err != nil {
		if _, unknown := errors.AsType[unknownChoice](err); unknown {
			badRequestError(c, err)
		} else {
			internalServerError(c, err)
		}
		return req, false
	}
	return req, true
}

// campaignText: what the campaign says, with the events and the teachings it
// shows as they are now. One that was deleted, cancelled or hidden since is
// left out: nothing false leaves.
func (s *Server) campaignText(ctx context.Context, campaign db.EmailCampaign) (mails.Campaign, error) {
	text := mails.Campaign{
		Template: campaign.Template,
		Subject:  campaign.Subject, Preview: campaign.Preview, Title: campaign.Title, Body: campaign.Body,
		ButtonLabel: campaign.ButtonLabel, ButtonURL: campaign.ButtonUrl, Language: campaign.Language,
	}
	var err error
	if text.Image, err = s.publicImage(ctx, campaign.ImageID); err != nil {
		return text, err
	}
	if campaign.EventID.Valid {
		if text.Event, err = s.mailEvent(ctx, campaign.EventID.Int64, true); err != nil {
			return text, err
		}
	}
	for _, id := range campaign.EventIds[:min(len(campaign.EventIds), mails.MaxEvents)] {
		event, err := s.mailEvent(ctx, id, true)
		if err != nil {
			return text, err
		}
		if event != nil {
			text.Events = append(text.Events, *event)
		}
	}
	for _, id := range campaign.TeachingIds[:min(len(campaign.TeachingIds), mails.MaxTeachings)] {
		teaching, err := s.store.GetTeaching(ctx, id)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !teaching.Published) {
			continue
		}
		if err != nil {
			return text, err
		}
		cover, err := s.publicImage(ctx, teaching.CoverID)
		if err != nil {
			return text, err
		}
		text.Teachings = append(text.Teachings, mails.Teaching{
			Title: teaching.Title, Speaker: teaching.Speaker, Minutes: int(teaching.DurationSeconds+30) / 60, Cover: cover,
		})
	}
	return text, nil
}

// renderForAdmin: the campaign as the signed-in admin would receive it.
func (s *Server) renderForAdmin(c *gin.Context, campaign db.EmailCampaign) (mails.Rendered, db.GetEmailRecipientRow, error) {
	admin, err := s.store.GetEmailRecipient(c, c.MustGet(authorizationPayloadKey).(*token.Payload).ID)
	if err != nil {
		return mails.Rendered{}, admin, err
	}
	text, err := s.campaignText(c, campaign)
	if err != nil {
		return mails.Rendered{}, admin, err
	}
	rendered, err := mails.RenderCampaign(s.mailSite(), text, mails.Reader{
		FirstName: admin.FirstName, UnsubscribeURL: s.newsURL(admin.ID, campaign.Language),
	})
	return rendered, admin, err
}

// POST /v1/admin/emails/preview: a campaign being written, not kept.
func (s *Server) previewEmailCampaign(c *gin.Context) {
	var req emailCampaignRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequestError(c, err)
		return
	}
	req = req.cleaned()
	rendered, _, err := s.renderForAdmin(c, db.EmailCampaign{
		Subject: req.Subject, Preview: req.Preview, Title: req.Title, Body: req.Body,
		ButtonLabel: req.ButtonLabel, ButtonUrl: req.ButtonURL, ImageID: nullID(req.ImageID), Language: req.Language,
		Template: req.Template, EventID: nullID(req.EventID), TeachingIds: req.TeachingIDs, EventIds: req.EventIDs,
	})
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, emailPreviewResponse{Subject: rendered.Subject, HTML: rendered.HTML})
}

type emailCampaignResponse struct {
	ID          int64          `json:"id"`
	Subject     string         `json:"subject"`
	Preview     string         `json:"preview"`
	Title       string         `json:"title"`
	Body        string         `json:"body"`
	ButtonLabel string         `json:"button_label"`
	ButtonURL   string         `json:"button_url"`
	Image       *mediaResponse `json:"image"`
	Language    string         `json:"language"`
	Audience    audienceFilter `json:"audience"`
	// letter, event, news, and what they show; [event_id] is null once the
	// event is deleted
	Template    string  `json:"template"`
	EventID     *int64  `json:"event_id"`
	TeachingIDs []int64 `json:"teaching_ids"`
	EventIDs    []int64 `json:"event_ids"`
	// draft, sending, sent, cancelled
	Status string `json:"status"`
	Author string `json:"author"`
	// the members chosen when it was sent, and those still waiting
	Recipients int32 `json:"recipients"`
	Pending    int32 `json:"pending"`
	// why it doesn't leave for now, in Brevo's words
	Problem      string     `json:"problem"`
	Sent         int32      `json:"sent"`
	Delivered    int32      `json:"delivered"`
	Opened       int32      `json:"opened"`
	Clicked      int32      `json:"clicked"`
	Unsubscribed int32      `json:"unsubscribed"`
	Bounced      int32      `json:"bounced"`
	Complaints   int32      `json:"complaints"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	StartedAt    *time.Time `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at"`
}

func (s *Server) emailCampaignResponses(c *gin.Context, rows []db.ListEmailCampaignsRow) ([]emailCampaignResponse, error) {
	ids, imageIDs := make([]int64, len(rows)), make([]int64, len(rows))
	for i, row := range rows {
		ids[i], imageIDs[i] = row.EmailCampaign.ID, row.EmailCampaign.ImageID.Int64
	}
	images, err := s.mediaByIDs(c, imageIDs)
	if err != nil {
		return nil, err
	}
	figures, err := s.store.ListEmailCampaignFigures(c, ids)
	if err != nil {
		return nil, err
	}
	responses := make([]emailCampaignResponse, len(rows))
	for i, row := range rows {
		campaign := row.EmailCampaign
		response := emailCampaignResponse{
			ID: campaign.ID, Subject: campaign.Subject, Preview: campaign.Preview, Title: campaign.Title, Body: campaign.Body,
			ButtonLabel: campaign.ButtonLabel, ButtonURL: campaign.ButtonUrl, Language: campaign.Language,
			Template: campaign.Template, EventID: idPtr(campaign.EventID),
			TeachingIDs: campaign.TeachingIds, EventIDs: campaign.EventIds,
			Status: campaign.Status, Author: row.Author, Recipients: campaign.RecipientsCount, Pending: row.Pending,
			CreatedAt: campaign.CreatedAt, UpdatedAt: campaign.UpdatedAt,
			StartedAt: timePtr(campaign.StartedAt), FinishedAt: timePtr(campaign.FinishedAt), Problem: row.Problem,
		}
		_ = json.Unmarshal(campaign.Audience, &response.Audience)
		if image, ok := images[campaign.ImageID.Int64]; ok {
			response.Image = &image
		}
		for _, figure := range figures {
			if figure.CampaignID == campaign.ID {
				response.Sent, response.Delivered, response.Opened, response.Clicked = figure.Sent, figure.Delivered, figure.Opened, figure.Clicked
				response.Unsubscribed, response.Bounced, response.Complaints = figure.Unsubscribed, figure.Bounced, figure.Complaints
			}
		}
		responses[i] = response
	}
	return responses, nil
}

// answerCampaign answers with the campaign [id] as it is now.
func (s *Server) answerCampaign(c *gin.Context, status int, id int64) {
	rows, err := s.store.ListEmailCampaigns(c, db.ListEmailCampaignsParams{OnlyID: id, Lim: 1})
	if err != nil {
		internalServerError(c, err)
		return
	}
	if len(rows) == 0 {
		resourceNotFoundError(c, "Campaign")
		return
	}
	responses, err := s.emailCampaignResponses(c, rows)
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, status, responses[0])
}

// campaignOf reads the campaign of the address; answers 404 itself.
func (s *Server) campaignOf(c *gin.Context) (db.EmailCampaign, bool) {
	var uri eventIDRequest
	if err := c.ShouldBindUri(&uri); err != nil {
		badRequestError(c, err)
		return db.EmailCampaign{}, false
	}
	campaign, err := s.store.GetEmailCampaign(c, uri.ID)
	if errors.Is(err, sql.ErrNoRows) {
		resourceNotFoundError(c, "Campaign")
		return campaign, false
	}
	if err != nil {
		internalServerError(c, err)
		return campaign, false
	}
	return campaign, true
}

func campaignNotDraft(c *gin.Context) {
	conflictError(c, errors.New("the campaign is not a draft any more"))
}

// GET /v1/admin/emails/campaigns?page=&size=: the drafts, then the latest sent.
func (s *Server) listEmailCampaigns(c *gin.Context) {
	var req pageRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		badRequestError(c, err)
		return
	}
	limit, offset := req.limits()
	rows, err := s.store.ListEmailCampaigns(c, db.ListEmailCampaignsParams{Lim: limit, Off: offset})
	if err != nil {
		internalServerError(c, err)
		return
	}
	total, err := s.store.CountEmailCampaigns(c)
	if err != nil {
		internalServerError(c, err)
		return
	}
	responses, err := s.emailCampaignResponses(c, rows)
	if err != nil {
		internalServerError(c, err)
		return
	}
	paginatedApiResponse(c, http.StatusOK, responses, MetaResponse{Total: total, Limit: limit, Offset: offset})
}

// GET /v1/admin/emails/campaigns/:id
func (s *Server) getEmailCampaign(c *gin.Context) {
	if campaign, ok := s.campaignOf(c); ok {
		s.answerCampaign(c, http.StatusOK, campaign.ID)
	}
}

// POST /v1/admin/emails/campaigns: a draft; nothing leaves.
func (s *Server) createEmailCampaign(c *gin.Context) {
	req, ok := s.readCampaign(c)
	if !ok {
		return
	}
	audience, _ := json.Marshal(req.Audience)
	campaign, err := s.store.CreateEmailCampaign(c, db.CreateEmailCampaignParams{
		Subject: req.Subject, Preview: req.Preview, Title: req.Title, Body: req.Body,
		ButtonLabel: req.ButtonLabel, ButtonUrl: req.ButtonURL, ImageID: nullID(req.ImageID),
		Language: req.Language, Audience: audience,
		Template: req.Template, EventID: nullID(req.EventID), TeachingIds: req.TeachingIDs, EventIds: req.EventIDs,
		AuthorID: nullID(c.MustGet(authorizationPayloadKey).(*token.Payload).ID),
	})
	if err != nil {
		internalServerError(c, err)
		return
	}
	s.answerCampaign(c, http.StatusCreated, campaign.ID)
}

// PUT /v1/admin/emails/campaigns/:id: a draft only (409 CONFLICT).
func (s *Server) updateEmailCampaign(c *gin.Context) {
	campaign, ok := s.campaignOf(c)
	if !ok {
		return
	}
	req, ok := s.readCampaign(c)
	if !ok {
		return
	}
	audience, _ := json.Marshal(req.Audience)
	_, err := s.store.UpdateEmailCampaign(c, db.UpdateEmailCampaignParams{
		ID: campaign.ID, Subject: req.Subject, Preview: req.Preview, Title: req.Title, Body: req.Body,
		ButtonLabel: req.ButtonLabel, ButtonUrl: req.ButtonURL, ImageID: nullID(req.ImageID),
		Language: req.Language, Audience: audience,
		Template: req.Template, EventID: nullID(req.EventID), TeachingIds: req.TeachingIDs, EventIds: req.EventIDs,
	})
	if errors.Is(err, sql.ErrNoRows) {
		campaignNotDraft(c)
		return
	}
	if err != nil {
		internalServerError(c, err)
		return
	}
	s.answerCampaign(c, http.StatusOK, campaign.ID)
}

// DELETE /v1/admin/emails/campaigns/:id: a draft only (409 CONFLICT).
func (s *Server) deleteEmailCampaign(c *gin.Context) {
	campaign, ok := s.campaignOf(c)
	if !ok {
		return
	}
	deleted, err := s.store.DeleteEmailCampaign(c, campaign.ID)
	if err != nil {
		internalServerError(c, err)
		return
	}
	if deleted == 0 {
		campaignNotDraft(c)
		return
	}
	c.Status(http.StatusNoContent)
}

// emailsReady answers 503 EMAILS_UNAVAILABLE on a server without Brevo.
func (s *Server) emailsReady(c *gin.Context) bool {
	if s.brevo != nil {
		return true
	}
	c.JSON(http.StatusServiceUnavailable, NewErrorResponse(http.StatusServiceUnavailable,
		"EMAILS_UNAVAILABLE", errors.New("no email leaves from this server")))
	return false
}

// POST /v1/admin/emails/campaigns/:id/test: the campaign, to the address of
// the signed-in admin, at once. 409 NO_EMAIL_ADDRESS when it can't go there,
// 502 EMAIL_NOT_SENT when Brevo doesn't take it.
func (s *Server) testEmailCampaign(c *gin.Context) {
	if !s.emailsReady(c) {
		return
	}
	campaign, ok := s.campaignOf(c)
	if !ok {
		return
	}
	rendered, admin, err := s.renderForAdmin(c, campaign)
	if err != nil {
		internalServerError(c, err)
		return
	}
	if reason := s.unreachable(admin); reason != "" {
		c.JSON(http.StatusConflict, NewErrorResponse(http.StatusConflict, "NO_EMAIL_ADDRESS", errors.New(reason)))
		return
	}
	// kept like the others, for the count of the day; the queue leaves it alone
	key := "test:" + uuid.NewString()
	if _, err := s.store.QueueEmail(c, db.QueueEmailParams{
		UserID: admin.ID, Kind: emailTest, Data: json.RawMessage(`{}`), DedupeKey: key, Priority: 9,
		SendAfter: time.Now().AddDate(1, 0, 0),
	}); err != nil {
		internalServerError(c, err)
		return
	}
	email, err := s.store.GetEmailByKey(c, key)
	if err != nil {
		internalServerError(c, err)
		return
	}
	messageID, err := s.brevo.Send(c, brevo.Message{
		To:      brevo.Address{Email: admin.Address, Name: strings.TrimSpace(admin.FirstName)},
		Subject: "[Test] " + rendered.Subject, HTML: rendered.HTML, Text: rendered.Text,
		Tag: emailTest, Key: email.SendKey.String(),
	})
	if err != nil {
		_ = s.store.CloseEmail(c, db.CloseEmailParams{ID: email.ID, Status: "failed", Error: err.Error()})
		c.JSON(http.StatusBadGateway, NewErrorResponse(http.StatusBadGateway, "EMAIL_NOT_SENT", err))
		return
	}
	if err := s.store.MarkEmailSent(c, db.MarkEmailSentParams{ID: email.ID, MessageID: messageID}); err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, gin.H{"address": admin.Address})
}

// POST /v1/admin/emails/campaigns/:id/send: the members of the audience who
// said yes are fixed now; the first batch leaves within a minute. 400
// NO_RECIPIENTS when there are none, 409 CONFLICT when it is already sent.
func (s *Server) sendEmailCampaign(c *gin.Context) {
	if !s.emailsReady(c) {
		return
	}
	campaign, ok := s.campaignOf(c)
	if !ok {
		return
	}
	if campaign.Status != "draft" {
		campaignNotDraft(c)
		return
	}
	var audience audienceFilter
	if err := json.Unmarshal(campaign.Audience, &audience); err != nil {
		internalServerError(c, err)
		return
	}
	_, ids, err := s.subscribers(c, audience)
	if err != nil {
		internalServerError(c, err)
		return
	}
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, NewErrorResponse(http.StatusBadRequest, "NO_RECIPIENTS",
			errors.New("no member who said yes matches this audience")))
		return
	}
	_, err = s.store.StartEmailCampaign(c, db.StartEmailCampaignParams{ID: campaign.ID, UserIds: ids})
	// asked twice at once
	if errors.Is(err, sql.ErrNoRows) || isUniqueViolation(err, "email_campaign_recipients_pkey") {
		campaignNotDraft(c)
		return
	}
	if err != nil {
		internalServerError(c, err)
		return
	}
	logFor(c).Info("email campaign started", "campaign", campaign.ID, "recipients", len(ids),
		"by", c.MustGet(authorizationPayloadKey).(*token.Payload).ID)
	s.answerCampaign(c, http.StatusOK, campaign.ID)
}

// POST /v1/admin/emails/campaigns/:id/cancel: what left has left, the rest
// doesn't leave. 409 CONFLICT when nothing is being sent.
func (s *Server) cancelEmailCampaign(c *gin.Context) {
	campaign, ok := s.campaignOf(c)
	if !ok {
		return
	}
	_, err := s.store.CancelEmailCampaign(c, campaign.ID)
	if errors.Is(err, sql.ErrNoRows) {
		conflictError(c, errors.New("the campaign is not being sent"))
		return
	}
	if err != nil {
		internalServerError(c, err)
		return
	}
	s.answerCampaign(c, http.StatusOK, campaign.ID)
}

// ----- the sending, in batches -----

// sendCampaigns finishes the batches left undone, then prepares and sends the
// next one when the day has room for it.
func (w *emailWorker) sendCampaigns(ctx context.Context) {
	if w.now().Before(w.campaignsAt) {
		return
	}
	if err := w.tryCampaigns(ctx); err != nil {
		w.campaignsAt = w.now().Add(campaignRetry)
		slog.Error("a campaign waits", "until", w.campaignsAt, "error", err)
	}
}

func (w *emailWorker) tryCampaigns(ctx context.Context) error {
	store := w.s.store
	unfinished, err := store.ListUnfinishedBatches(ctx)
	if err != nil {
		return err
	}
	for _, batch := range unfinished {
		if err := w.resumeBatch(ctx, batch); err != nil {
			return err
		}
	}
	campaigns, err := store.ListSendingEmailCampaigns(ctx)
	if err != nil {
		return err
	}
	for _, campaign := range campaigns {
		left, err := store.CountEmailCampaignRecipients(ctx, campaign.ID)
		if err != nil {
			return err
		}
		if left.Pending == 0 {
			if err := store.FinishEmailCampaign(ctx, campaign.ID); err != nil {
				return err
			}
			slog.Info("email campaign sent", "campaign", campaign.ID, "skipped", left.Skipped)
			continue
		}
		size, err := w.batchSize(ctx, int(left.Pending))
		if err != nil {
			return err
		}
		if size == 0 {
			continue
		}
		if err := w.sendBatch(ctx, campaign, size); err != nil {
			return err
		}
	}
	return nil
}

// batchSize: how many of the [pending] members the day has room for, 0 to
// wait. The automatic emails keep their part.
func (w *emailWorker) batchSize(ctx context.Context, pending int) (int, error) {
	room, sent, err := w.s.emailRoom(ctx, w.now())
	if err != nil {
		return 0, err
	}
	waiting, err := w.s.store.CountPendingEmails(ctx)
	if err != nil {
		return 0, err
	}
	daily := w.s.config.Email.CampaignDaily
	size := min(room-int(waiting), daily-int(sent.Campaigns), pending)
	if size <= 0 || size < min(pending, daily, smallestBatch) {
		return 0, nil
	}
	return size, nil
}

// sendBatch: a list in Brevo, its contacts, a campaign for this list.
func (w *emailWorker) sendBatch(ctx context.Context, campaign db.EmailCampaign, size int) error {
	store, carrier := w.s.store, w.s.brevo
	recipients, err := store.ListPendingCampaignRecipients(ctx, db.ListPendingCampaignRecipientsParams{CampaignID: campaign.ID, Lim: int32(size)})
	if err != nil {
		return err
	}
	name := fmt.Sprintf("CMFI %d · %s", campaign.ID, w.now().UTC().Format("2006-01-02 15:04"))
	list, listErr := carrier.CreateList(ctx, name)
	batch, err := store.CreateEmailCampaignBatch(ctx, db.CreateEmailCampaignBatchParams{
		CampaignID: campaign.ID, Recipients: int32(len(recipients)), BrevoListID: list,
	})
	if err != nil {
		return err
	}
	if listErr != nil {
		return w.dropBatch(ctx, batch.ID, listErr)
	}

	added := int32(0)
	for _, userID := range recipients {
		ok, err := w.addRecipient(ctx, batch, userID)
		if err != nil {
			return w.dropBatch(ctx, batch.ID, err)
		}
		if ok {
			added++
		}
	}
	if added == 0 {
		// they all left meanwhile: nothing to send
		return store.CloseEmailCampaignBatch(ctx, db.CloseEmailCampaignBatchParams{ID: batch.ID, Status: "failed"})
	}

	text, err := w.s.campaignText(ctx, campaign)
	if err != nil {
		return w.dropBatch(ctx, batch.ID, err)
	}
	rendered, err := mails.RenderCampaign(w.s.mailSite(), text, mails.Reader{Merge: true})
	if err != nil {
		return w.dropBatch(ctx, batch.ID, err)
	}
	id, err := carrier.CreateCampaign(ctx, brevo.Campaign{
		Name: name, Subject: rendered.Subject, HTML: rendered.HTML, List: list,
	})
	if err != nil {
		return w.dropBatch(ctx, batch.ID, err)
	}
	batch.BrevoCampaignID = id
	if err := store.SetBatchBrevoCampaign(ctx, db.SetBatchBrevoCampaignParams{ID: batch.ID, BrevoCampaignID: id, Recipients: added}); err != nil {
		return err
	}
	return w.launchBatch(ctx, batch)
}

// addRecipient puts a member in the list of [batch]; false for one who left
// meanwhile, or whose address can't receive.
func (w *emailWorker) addRecipient(ctx context.Context, batch db.EmailCampaignBatch, userID int64) (bool, error) {
	store := w.s.store
	set := func(status string, id int64) error {
		return store.SetCampaignRecipient(ctx, db.SetCampaignRecipientParams{
			CampaignID: batch.CampaignID, UserID: userID, Status: status, BatchID: nullID(id),
		})
	}
	member, err := store.GetEmailRecipient(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !member.News || w.s.unreachable(member) != "" {
		return false, set("skipped", 0)
	}
	for try := 1; ; try++ {
		if err := wait(ctx, w.contactPause); err != nil {
			return false, err
		}
		err = w.s.brevo.SaveContact(ctx, member.Address, strings.TrimSpace(member.FirstName), batch.BrevoListID)
		// the same contact twice changes nothing
		if !errors.Is(err, brevo.ErrUnknown) || try == 3 {
			break
		}
	}
	if _, refused := errors.AsType[*brevo.RefusedError](err); refused && !errors.Is(err, brevo.ErrPaused) && !errors.Is(err, brevo.ErrUnknown) {
		return false, set("skipped", 0)
	}
	if err != nil {
		return false, err
	}
	return true, set("added", batch.ID)
}

func wait(ctx context.Context, pause time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(pause):
		return nil
	}
}

// launchBatch asks Brevo to send a batch that is ready. When it can't for
// now, the batch stays ready, with the reason.
func (w *emailWorker) launchBatch(ctx context.Context, batch db.EmailCampaignBatch) error {
	campaign, err := w.s.store.GetEmailCampaign(ctx, batch.CampaignID)
	if err != nil {
		return err
	}
	if campaign.Status != "sending" {
		// cancelled while it was prepared
		return w.closeBatch(ctx, batch.ID, "")
	}
	if err := w.s.brevo.SendCampaign(ctx, batch.BrevoCampaignID); err != nil {
		return errors.Join(err, w.s.store.CloseEmailCampaignBatch(ctx, db.CloseEmailCampaignBatchParams{
			ID: batch.ID, Status: "preparing", Error: err.Error(),
		}))
	}
	return w.s.store.CloseEmailCampaignBatch(ctx, db.CloseEmailCampaignBatchParams{ID: batch.ID, Status: "sent"})
}

// resumeBatch: a batch cut by a restart, or that Brevo didn't take. Asked
// first whether it left: nobody receives a campaign twice.
func (w *emailWorker) resumeBatch(ctx context.Context, batch db.EmailCampaignBatch) error {
	if batch.BrevoCampaignID == 0 {
		return w.closeBatch(ctx, batch.ID, "interrupted")
	}
	stats, err := w.s.brevo.CampaignStats(ctx, batch.BrevoCampaignID)
	if err != nil {
		return err
	}
	if stats.Status == "draft" {
		return w.launchBatch(ctx, batch)
	}
	return w.s.store.CloseEmailCampaignBatch(ctx, db.CloseEmailCampaignBatchParams{ID: batch.ID, Status: "sent"})
}

// closeBatch: it didn't leave; its members wait for another one.
func (w *emailWorker) closeBatch(ctx context.Context, id int64, reason string) error {
	return errors.Join(
		w.s.store.ReleaseBatchRecipients(ctx, nullID(id)),
		w.s.store.CloseEmailCampaignBatch(ctx, db.CloseEmailCampaignBatchParams{ID: id, Status: "failed", Error: reason}),
	)
}

// dropBatch closes a batch that [cause] stopped, and gives [cause] back.
func (w *emailWorker) dropBatch(ctx context.Context, id int64, cause error) error {
	// the server stops: said on the way out all the same
	return errors.Join(cause, w.closeBatch(context.WithoutCancel(ctx), id, cause.Error()))
}

// ----- what became of the campaigns -----

// The statuses of Brevo for a campaign it stopped itself (a review, too many
// complaints).
var stoppedByBrevo = []string{"suspended", "rejected"}

// refreshCampaigns reads the figures of the campaigns again, and forgets the
// lists of the old ones.
func (w *emailWorker) refreshCampaigns(ctx context.Context) {
	store := w.s.store
	batches, err := store.ListBatchesToRefresh(ctx)
	if err != nil {
		slog.Error("cannot list the campaigns to refresh", "error", err)
		return
	}
	for _, batch := range batches {
		stats, err := w.s.brevo.CampaignStats(ctx, batch.BrevoCampaignID)
		if errors.Is(err, brevo.ErrPaused) || errors.Is(err, brevo.ErrUnknown) {
			slog.Warn("cannot read the figures of a campaign for now", "error", err)
			return
		}
		if err != nil {
			// deleted in Brevo: the last figures stay
			slog.Warn("cannot read the figures of a campaign", "campaign", batch.CampaignID, "error", err)
			stats = brevo.Stats{
				Delivered: batch.Delivered, Opened: batch.Opened, Clicked: batch.Clicked,
				Unsubscribed: batch.Unsubscribed, Bounced: batch.Bounced, Complaints: batch.Complaints,
			}
		}
		if slices.Contains(stoppedByBrevo, stats.Status) && batch.Error == "" {
			err = store.CloseEmailCampaignBatch(ctx, db.CloseEmailCampaignBatchParams{ID: batch.ID, Status: "sent", Error: "stopped by Brevo: " + stats.Status})
		} else {
			err = nil
		}
		if err := errors.Join(err, store.SaveBatchStats(ctx, db.SaveBatchStatsParams{
			ID: batch.ID, Delivered: stats.Delivered, Opened: stats.Opened, Clicked: stats.Clicked,
			Unsubscribed: stats.Unsubscribed, Bounced: stats.Bounced, Complaints: stats.Complaints,
		})); err != nil {
			slog.Error("cannot keep the figures of a campaign", "campaign", batch.CampaignID, "error", err)
			return
		}
	}
	old, err := store.ListOldBatchLists(ctx)
	if err != nil {
		slog.Error("cannot list the old lists", "error", err)
		return
	}
	for _, batch := range old {
		if err := w.s.brevo.DeleteList(ctx, batch.BrevoListID); err != nil {
			slog.Warn("cannot delete a list in Brevo", "list", batch.BrevoListID, "error", err)
			return
		}
		if err := store.ForgetBatchList(ctx, batch.ID); err != nil {
			slog.Error("cannot forget a list", "error", err)
			return
		}
	}
}
