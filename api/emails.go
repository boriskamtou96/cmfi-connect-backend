package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/brevo"
	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/mails"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/token"
	"github.com/gin-gonic/gin"
)

// The emails, through Brevo. What happens in the app only queues them (the
// table emails): [Server.SendEmails] sends them, within the 300 a day of the
// free plan, the most urgent first. A failure here never fails the sign-up,
// the payment… it follows.

// The order they leave in when the day is short of room.
const (
	priorityPassword = 1
	priorityReceipt  = 2
	priorityPremium  = 2
	priorityEnding   = 3
	priorityWelcome  = 5
)

const (
	// a new account registers its phone (and so its language) first
	welcomeDelay = 3 * time.Minute
	// an email still waiting after that says nothing useful any more
	emailTooOld = 7 * 24 * time.Hour
	// the reminder before the end of a Premium that doesn't renew
	endingNotice = 3 * 24 * time.Hour
	// the emails tried in one turn
	emailsPerTurn = 50
)

// The kind of the emails an admin sends to themself; not one of [mails].
const emailTest = "test"

// ----- what queues an email -----

func (s *Server) queueEmail(ctx context.Context, userID int64, kind, key string, priority int16, delay time.Duration, data mails.Data) {
	if s.brevo == nil {
		return
	}
	raw, err := json.Marshal(data)
	if err == nil {
		_, err = s.store.QueueEmail(ctx, db.QueueEmailParams{
			UserID: userID, Kind: kind, Data: raw, DedupeKey: key, Priority: priority, SendAfter: time.Now().Add(delay),
		})
	}
	if err != nil {
		slog.Error("cannot queue an email", "kind", kind, "user_id", userID, "error", err)
	}
}

// emailWelcome: a new account; [news] is the box of the sign-up form, kept
// only when ticked (unticked, the welcome email asks once).
func (s *Server) emailWelcome(ctx context.Context, userID int64, news bool) {
	if news {
		if err := s.saveNews(ctx, userID, true, newsFromSignup); err != nil {
			slog.Error("cannot keep the choice of the news", "user_id", userID, "error", err)
		}
	}
	s.queueEmail(ctx, userID, mails.Welcome, fmt.Sprintf("welcome:%d", userID), priorityWelcome, welcomeDelay, mails.Data{})
}

// emailPasswordChanged: whoever changed it, the member is told.
func (s *Server) emailPasswordChanged(ctx context.Context, userID int64) {
	now := time.Now()
	s.queueEmail(ctx, userID, mails.Password, fmt.Sprintf("password:%d:%d", userID, now.Unix()), priorityPassword, 0, mails.Data{At: &now})
}

// paymentData: the lines of a receipt.
func paymentData(payment db.Payment) mails.Data {
	now := time.Now()
	return mails.Data{
		Amount: payment.Amount, Currency: payment.Currency, At: &now,
		Reference: strings.ToUpper(payment.ID.String()[:8]),
	}
}

// emailPremium: Premium paid on the website, until [until] (nil: for life).
func (s *Server) emailPremium(ctx context.Context, payment db.Payment, until *time.Time) {
	data := paymentData(payment)
	data.Plan, data.Until, data.Renewal = payment.PremiumPlan, until, payment.Renewal
	s.queueEmail(ctx, payment.UserID.Int64, mails.Premium, "premium:"+payment.ID.String(), priorityPremium, 0, data)
}

// emailReceipt: a donation, or a paid event.
func (s *Server) emailReceipt(ctx context.Context, payment db.Payment) {
	if s.brevo == nil || !payment.UserID.Valid {
		return
	}
	data := paymentData(payment)
	if payment.EventID.Valid {
		event, err := s.store.GetEvent(ctx, payment.EventID.Int64)
		if err != nil {
			slog.Error("cannot read the event of a receipt", "payment", payment.ID, "error", err)
			return
		}
		data.EventID, data.Event, data.People = event.ID, event.Title, payment.People
	}
	s.queueEmail(ctx, payment.UserID.Int64, mails.Receipt, "receipt:"+payment.ID.String(), priorityReceipt, 0, data)
}

// The stores, as their customers know them.
var storeNames = map[string]string{
	"APP_STORE": "App Store", "MAC_APP_STORE": "App Store", "PLAY_STORE": "Google Play", "TEST_STORE": "Test Store",
}

// emailStorePremium: Premium bought in a store. Only its first purchase: the
// store itself writes for each renewal.
func (s *Server) emailStorePremium(ctx context.Context, userID int64, event revenueCatEvent) {
	if event.Type != rcInitialPurchase && event.Type != rcNonRenewingPurchase {
		return
	}
	data := mails.Data{
		Plan: storePlan(event.ProductID), Store: storeNames[event.Store],
		Trial: event.PeriodType == "TRIAL", Until: timePtr(event.expiration()),
	}
	if event.forLife() {
		data.Plan = "lifetime"
	}
	s.queueEmail(ctx, userID, mails.Premium, "premium:rc:"+event.ID, priorityPremium, 0, data)
}

// storePlan: the plan of a product of the stores ("cmfi_premium_yearly"), ""
// when its name doesn't say.
func storePlan(product string) string {
	product = strings.ToLower(product)
	for _, plan := range []struct{ plan, name string }{
		{"lifetime", "lifetime"}, {"six_month", "six"}, {"six_month", "6"},
		{"yearly", "year"}, {"yearly", "annual"}, {"monthly", "month"},
	} {
		if strings.Contains(product, plan.name) {
			return plan.plan
		}
	}
	return ""
}

// queuePremiumEndings: the members whose Premium of the website ends within
// 3 days, with nothing after it. Once each: the key holds the date.
func (s *Server) queuePremiumEndings(ctx context.Context, now time.Time) error {
	endings, err := s.store.ListEndingPremiums(ctx, now.Add(endingNotice))
	if err != nil {
		return err
	}
	for _, ending := range endings {
		s.queueEmail(ctx, ending.UserID, mails.PremiumEnding,
			fmt.Sprintf("premium_ending:%d:%s", ending.UserID, ending.Until.UTC().Format(time.DateOnly)),
			priorityEnding, 0, mails.Data{Until: &ending.Until})
	}
	return nil
}

// ----- the sending -----

// emailWorker is what the sending remembers from a turn to the next.
type emailWorker struct {
	s   *Server
	now func() time.Time
	// the account of Brevo is ready ([brevo.Client.Setup])
	ready bool
	// not before these times: the setup again after a failure, the reminders
	// of Premium, the figures of the campaigns, a campaign after a refusal
	setupAt, endingsAt, figuresAt, campaignsAt time.Time
	// between two contacts given to Brevo (10 a second at most)
	contactPause time.Duration
}

func (s *Server) newEmailWorker() *emailWorker {
	return &emailWorker{s: s, now: time.Now, contactPause: 120 * time.Millisecond}
}

// SendEmails sends the emails until [ctx] ends, looking every minute. Only
// one server does it at a time, like [Server.ReconcilePayments].
func (s *Server) SendEmails(ctx context.Context) {
	if s.brevo == nil {
		return
	}
	worker := s.newEmailWorker()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		worker.turn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// turn does what is due. A panic is logged and the next turn comes.
func (w *emailWorker) turn(ctx context.Context) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("panic while sending the emails", "panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
		}
	}()
	now := w.now()
	if !w.ready && !now.Before(w.setupAt) {
		w.setup(ctx, now)
	}
	if !now.Before(w.endingsAt) {
		w.endingsAt = now.Add(time.Hour)
		if err := w.s.queuePremiumEndings(ctx, now); err != nil {
			slog.Error("cannot list the premiums about to end", "error", err)
		}
	}
	if !w.sendQueued(ctx) {
		return
	}
	w.tellContactChanges(ctx)
	// the contacts of a campaign carry an attribute the setup makes
	if w.ready {
		w.sendCampaigns(ctx)
	}
	if !now.Before(w.figuresAt) {
		w.figuresAt = now.Add(10 * time.Minute)
		w.refreshCampaigns(ctx)
	}
}

func (w *emailWorker) setup(ctx context.Context, now time.Time) {
	webhook := ""
	if base := strings.TrimSuffix(w.s.config.Push.PublicURL, "/"); strings.HasPrefix(base, "https://") {
		webhook = base + "/v1/webhooks/brevo"
	}
	if err := w.s.brevo.Setup(ctx, webhook, w.s.config.Email.WebhookToken); err != nil {
		w.setupAt = now.Add(15 * time.Minute)
		slog.Error("cannot prepare the account of Brevo", "error", err)
		return
	}
	w.ready = true
}

// room: how many emails can still leave in the 24 hours that end now.
func (s *Server) emailRoom(ctx context.Context, now time.Time) (int, db.CountEmailsSentSinceRow, error) {
	sent, err := s.store.CountEmailsSentSince(ctx, sql.NullTime{Time: now.Add(-24 * time.Hour), Valid: true})
	return s.config.Email.DailyLimit - int(sent.Automatic) - int(sent.Campaigns), sent, err
}

// sendQueued sends the emails that wait, as many as the day allows. False
// when Brevo takes nothing for now: nothing else is worth trying.
func (w *emailWorker) sendQueued(ctx context.Context) bool {
	room, _, err := w.s.emailRoom(ctx, w.now())
	if err != nil {
		slog.Error("cannot count the emails of the day", "error", err)
		return false
	}
	if room <= 0 {
		return true
	}
	emails, err := w.s.store.ListEmailsToSend(ctx, int32(min(room, emailsPerTurn)))
	if err != nil {
		slog.Error("cannot list the emails to send", "error", err)
		return false
	}
	for _, email := range emails {
		if ctx.Err() != nil {
			return false
		}
		if err := w.send(ctx, email); errors.Is(err, brevo.ErrPaused) {
			slog.Warn("brevo takes no email for now", "waiting", len(emails), "error", err)
			return false
		} else if err != nil {
			slog.Error("an email was not sent", "id", email.ID, "kind", email.Kind, "user_id", email.UserID, "error", err)
		}
	}
	return true
}

// send gives one email to Brevo and keeps what became of it.
func (w *emailWorker) send(ctx context.Context, email db.Email) error {
	s := w.s
	closeEmail := func(status, reason string) error {
		return s.store.CloseEmail(ctx, db.CloseEmailParams{ID: email.ID, Status: status, Error: reason})
	}
	now := w.now()
	// tried without an answer for so long that Brevo forgot its key: once
	// more could be twice
	if email.FirstTryAt.Valid && now.Sub(email.FirstTryAt.Time) > brevo.KeyLifetime {
		return closeEmail("failed", "no answer from Brevo")
	}
	if now.Sub(email.CreatedAt) > emailTooOld {
		return closeEmail("skipped", "waited too long")
	}
	member, err := s.store.GetEmailRecipient(ctx, email.UserID)
	if err != nil {
		return err
	}
	if reason := s.unreachable(member); reason != "" {
		return closeEmail("skipped", reason)
	}
	var data mails.Data
	if err := json.Unmarshal(email.Data, &data); err != nil {
		return errors.Join(err, closeEmail("failed", err.Error()))
	}
	if email.Kind == mails.Receipt && data.EventID != 0 {
		// its date and place as they are now, not as they were when it was paid
		if data.Ticket, err = s.mailEvent(ctx, data.EventID, false); err != nil {
			return err
		}
	}
	reader := mails.Member{FirstName: member.FirstName, LastName: member.LastName, Username: member.Username, Language: member.Language}
	// asked once: neither after a yes nor after a no
	_, err = s.store.GetEmailPreference(ctx, member.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err != nil {
		reader.NewsURL = s.newsURL(member.ID, member.Language)
	}
	rendered, err := mails.Render(s.mailSite(), email.Kind, reader, data)
	if err != nil {
		return errors.Join(err, closeEmail("failed", err.Error()))
	}

	if email, err = s.store.StartEmailTry(ctx, email.ID); err != nil {
		return err
	}
	messageID, err := s.brevo.Send(ctx, brevo.Message{
		To:      brevo.Address{Email: member.Address, Name: strings.TrimSpace(member.FirstName)},
		Subject: rendered.Subject, HTML: rendered.HTML, Text: rendered.Text,
		Tag: email.Kind, Key: email.SendKey.String(),
	})
	switch {
	case err == nil:
		return s.store.MarkEmailSent(ctx, db.MarkEmailSentParams{ID: email.ID, MessageID: messageID})
	case errors.Is(err, brevo.ErrPaused):
		return errors.Join(err, s.store.UndoEmailTry(ctx, email.ID))
	case errors.Is(err, brevo.ErrUnknown):
		return errors.Join(err, s.store.RetryEmail(ctx, db.RetryEmailParams{
			ID: email.ID, SendAfter: now.Add(time.Duration(email.Attempts) * 2 * time.Minute), Error: err.Error(),
		}))
	default:
		return errors.Join(err, closeEmail("failed", err.Error()))
	}
}

// mailEvent: the event [id] as an email shows it, nil when it is deleted, or
// when it isn't [published] and has to be. Its times are those of its place.
func (s *Server) mailEvent(ctx context.Context, id int64, published bool) (*mails.Event, error) {
	event, err := s.store.GetEvent(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && published && event.Status != "published") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sessions, err := s.store.ListEventSessions(ctx, id)
	if err != nil {
		return nil, err
	}
	poster, err := s.publicImage(ctx, event.PosterID)
	if err != nil {
		return nil, err
	}
	place, err := time.LoadLocation(event.TimeZone)
	if err != nil {
		place = time.UTC
	}
	shown := &mails.Event{
		ID: event.ID, Title: event.Title, Theme: event.Theme, ThemeVerse: event.ThemeVerse,
		StartsAt: event.StartsAt.In(place), EndsAt: event.EndsAt.In(place), Venue: event.Venue, City: event.City,
		Poster: poster, Sessions: make([]mails.Session, len(sessions)),
	}
	for i, session := range sessions {
		shown.Sessions[i] = mails.Session{
			StartsAt: session.StartsAt.In(place), Title: session.Title, Speaker: session.Speaker, Place: session.Place,
		}
		if session.EndsAt.Valid {
			end := session.EndsAt.Time.In(place)
			shown.Sessions[i].EndsAt = &end
		}
	}
	return shown, nil
}

// publicImage: the address of an image as an email can load it, "" without
// one, or when it can't be reached from outside, on a developer's machine.
func (s *Server) publicImage(ctx context.Context, id sql.NullInt64) (string, error) {
	if !id.Valid {
		return "", nil
	}
	rows, err := s.store.ListMediaByIDs(ctx, []int64{id.Int64})
	if err != nil || len(rows) == 0 {
		return "", err
	}
	address := mediaURL(rows[0].Key)
	if !strings.HasPrefix(address, "/") {
		return address, nil
	}
	if base := strings.TrimSuffix(s.config.Push.PublicURL, "/"); base != "" {
		return base + address, nil
	}
	return "", nil
}

// unreachable: why no email goes to [member], "" when one may.
func (s *Server) unreachable(member db.GetEmailRecipientRow) string {
	switch {
	case member.Address == "":
		return "no address"
	case !plausibleAddress(member.Address):
		return "not an address"
	case member.Blocked:
		return "the address refuses the emails"
	case !s.mayEmail(member.Address):
		return "not in EMAIL_ONLY_TO"
	}
	return ""
}

// plausibleAddress: typed by hand at the sign-up, never checked.
func plausibleAddress(address string) bool {
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Address != address {
		return false
	}
	_, domain, _ := strings.Cut(address, "@")
	return strings.Contains(domain, ".")
}

// mayEmail: on the staging, only the addresses of EMAIL_ONLY_TO.
func (s *Server) mayEmail(address string) bool {
	only := s.config.Email.OnlyTo
	return len(only) == 0 || slices.ContainsFunc(only, func(allowed string) bool { return strings.EqualFold(allowed, address) })
}

func (s *Server) mailSite() mails.Site {
	return mails.Site{URL: strings.TrimSuffix(s.config.Email.SiteURL, "/"), Support: s.config.Email.Sender}
}

// tellContactChanges tells Brevo who left, who came back, who to forget.
func (w *emailWorker) tellContactChanges(ctx context.Context) {
	changes, err := w.s.store.ListEmailContactChanges(ctx)
	if err != nil {
		slog.Error("cannot list the contacts to change", "error", err)
		return
	}
	for _, change := range changes {
		if w.s.mayEmail(change.Address) {
			switch change.Change {
			case "delete":
				err = w.s.brevo.DeleteContact(ctx, change.Address)
			case "allow":
				err = w.s.brevo.AllowContact(ctx, change.Address)
			default:
				err = w.s.brevo.BlockContact(ctx, change.Address)
			}
		}
		if errors.Is(err, brevo.ErrPaused) || errors.Is(err, brevo.ErrUnknown) {
			slog.Warn("a contact will be changed later", "change", change.Change, "error", err)
			return
		}
		if err != nil {
			// refused for good (not an address…): nothing more to say to Brevo
			slog.Warn("brevo refused to change a contact", "change", change.Change, "error", err)
		}
		if err = w.s.store.DeleteEmailContactChange(ctx, db.DeleteEmailContactChangeParams{Address: change.Address, Change: change.Change}); err != nil {
			slog.Error("cannot forget a contact change", "error", err)
			return
		}
	}
}

// ----- an account that goes -----

// emailAddressOf: the address Brevo may know [userID] by, read before the
// account is deleted.
func (s *Server) emailAddressOf(ctx context.Context, userID int64) string {
	if s.brevo == nil {
		return ""
	}
	member, err := s.store.GetEmailRecipient(ctx, userID)
	if err != nil {
		return ""
	}
	return member.Address
}

func (s *Server) forgetEmailAddress(ctx context.Context, address string) {
	if address == "" {
		return
	}
	if err := s.store.SaveEmailContactChange(ctx, db.SaveEmailContactChangeParams{Address: address, Change: "delete"}); err != nil {
		slog.Error("cannot forget an address at Brevo", "error", err)
	}
}

// ----- the news: yes or no -----

// Where a member gave their answer (email_preferences.source).
const (
	newsFromSignup   = "signup"
	newsFromSettings = "settings"
	newsFromLink     = "link"
	newsUnsubscribed = "unsubscribed"
	newsComplaint    = "complaint"
)

// saveNews keeps the answer of a member, and tells Brevo.
func (s *Server) saveNews(ctx context.Context, userID int64, news bool, source string) error {
	if err := s.store.SaveEmailPreference(ctx, db.SaveEmailPreferenceParams{UserID: userID, News: news, Source: source}); err != nil {
		return err
	}
	address := s.emailAddressOf(ctx, userID)
	if address == "" {
		return nil
	}
	change := "block"
	if news {
		change = "allow"
	}
	return s.store.SaveEmailContactChange(ctx, db.SaveEmailContactChangeParams{Address: address, Change: change})
}

type emailPreferencesResponse struct {
	News bool `json:"news"`
	// false: never asked
	Answered bool `json:"answered"`
	// where the emails go, "" without an address
	Address string `json:"address"`
}

func (s *Server) sendEmailPreferences(c *gin.Context, userID int64) {
	member, err := s.store.GetEmailRecipient(c, userID)
	if errors.Is(err, sql.ErrNoRows) {
		resourceNotFoundError(c, "user")
		return
	}
	if err != nil {
		internalServerError(c, err)
		return
	}
	_, err = s.store.GetEmailPreference(c, userID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, emailPreferencesResponse{News: member.News, Answered: err == nil, Address: member.Address})
}

// GET /v1/users/me/email-preferences
func (s *Server) getMyEmailPreferences(c *gin.Context) {
	s.sendEmailPreferences(c, c.MustGet(authorizationPayloadKey).(*token.Payload).ID)
}

type emailPreferencesRequest struct {
	News *bool `json:"news" binding:"required"`
}

// PUT /v1/users/me/email-preferences {"news": true}
func (s *Server) updateMyEmailPreferences(c *gin.Context) {
	var req emailPreferencesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequestError(c, err)
		return
	}
	userID := c.MustGet(authorizationPayloadKey).(*token.Payload).ID
	if err := s.saveNews(c, userID, *req.News, newsFromSettings); err != nil {
		internalServerError(c, err)
		return
	}
	s.sendEmailPreferences(c, userID)
}

// The link of an email leads to the page /news of the site, which asks for a
// click: the mail filters that open every link say yes to nothing. It holds
// the number of the member and a signature, no address.

func (s *Server) newsSignature(userID int64) string {
	key := hmac.New(sha256.New, []byte(s.config.Token.SecretKey))
	key.Write([]byte("cmfi-connect/email-news/v1"))
	signature := hmac.New(sha256.New, key.Sum(nil))
	signature.Write([]byte(strconv.FormatInt(userID, 10)))
	return base64.RawURLEncoding.EncodeToString(signature.Sum(nil))
}

func (s *Server) newsURL(userID int64, language string) string {
	page := s.mailSite().Page(mails.LanguageOf(language), "/news")
	return page + "?" + url.Values{"m": {strconv.FormatInt(userID, 10)}, "k": {s.newsSignature(userID)}}.Encode()
}

type newsLinkRequest struct {
	Member    int64  `json:"m" form:"m" binding:"required,min=1"`
	Signature string `json:"k" form:"k" binding:"required,max=100"`
}

// newsLinkOf reads whose link this is; answers 404 to one we didn't sign.
func (s *Server) newsLinkOf(c *gin.Context, link newsLinkRequest) (db.GetEmailRecipientRow, bool) {
	if !hmac.Equal([]byte(link.Signature), []byte(s.newsSignature(link.Member))) {
		resourceNotFoundError(c, "Link")
		return db.GetEmailRecipientRow{}, false
	}
	member, err := s.store.GetEmailRecipient(c, link.Member)
	if errors.Is(err, sql.ErrNoRows) {
		resourceNotFoundError(c, "Link")
		return member, false
	}
	if err != nil {
		internalServerError(c, err)
		return member, false
	}
	return member, true
}

type newsResponse struct {
	News bool `json:"news"`
}

// GET /v1/emails/news?m=&k=: whether the member of this link gets the news.
func (s *Server) getNewsOfLink(c *gin.Context) {
	var link newsLinkRequest
	if err := c.ShouldBindQuery(&link); err != nil {
		badRequestError(c, err)
		return
	}
	if member, ok := s.newsLinkOf(c, link); ok {
		apiResponse(c, http.StatusOK, newsResponse{News: member.News})
	}
}

// POST /v1/emails/news {"m", "k", "news"}: yes or no, from the page.
func (s *Server) setNewsOfLink(c *gin.Context) {
	var req struct {
		newsLinkRequest
		emailPreferencesRequest
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequestError(c, err)
		return
	}
	member, ok := s.newsLinkOf(c, req.newsLinkRequest)
	if !ok {
		return
	}
	if err := s.saveNews(c, member.ID, *req.News, newsFromLink); err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, newsResponse{News: *req.News})
}
