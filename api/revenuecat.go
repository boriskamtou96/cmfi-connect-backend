package api

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/utils"
	"github.com/gin-gonic/gin"
)

// RevenueCat's webhook: the Premium bought in the App Store and Google Play.
// The apps ask RevenueCat themselves; the server keeps it too, so that
// GET /v1/premium/status, the admin and the stats know it. A customer of
// RevenueCat is an account ("12"); in the dev app, "12-dev-<time>" (staging
// only).

// The events of RevenueCat the server reads.
const (
	rcInitialPurchase      = "INITIAL_PURCHASE"
	rcRenewal              = "RENEWAL"
	rcCancellation         = "CANCELLATION"
	rcUncancellation       = "UNCANCELLATION"
	rcExpiration           = "EXPIRATION"
	rcBillingIssue         = "BILLING_ISSUE"
	rcProductChange        = "PRODUCT_CHANGE"
	rcNonRenewingPurchase  = "NON_RENEWING_PURCHASE"
	rcSubscriptionExtended = "SUBSCRIPTION_EXTENDED"
	rcTemporaryEntitlement = "TEMPORARY_ENTITLEMENT_GRANT"
	rcTransfer             = "TRANSFER"
	rcTest                 = "TEST"
)

// What becomes of an event (revenuecat_events.outcome).
const (
	rcApplied          = "applied"
	rcStale            = "stale"
	rcOtherEnvironment = "other_environment"
	rcUnknownCustomer  = "unknown_customer"
	rcIgnored          = "ignored"
)

// revenueCatEvent: the fields of an event the server reads
// (https://www.revenuecat.com/docs/integrations/webhooks/event-types-and-fields).
type revenueCatEvent struct {
	ID                string   `json:"id"`
	Type              string   `json:"type"`
	AppUserID         string   `json:"app_user_id"`
	OriginalAppUserID string   `json:"original_app_user_id"`
	Aliases           []string `json:"aliases"`
	TransferredFrom   []string `json:"transferred_from"`
	TransferredTo     []string `json:"transferred_to"`
	ProductID         string   `json:"product_id"`
	PeriodType        string   `json:"period_type"`
	Store             string   `json:"store"`
	Environment       string   `json:"environment"`
	EventTimestampMs  int64    `json:"event_timestamp_ms"`
	ExpirationAtMs    *int64   `json:"expiration_at_ms"`
	// CUSTOMER_SUPPORT: refunded
	CancelReason string `json:"cancel_reason"`
}

// at: when the event happened (now, when RevenueCat doesn't say).
func (e revenueCatEvent) at() time.Time {
	if e.EventTimestampMs <= 0 {
		return time.Now().UTC()
	}
	return time.UnixMilli(e.EventTimestampMs).UTC()
}

func (e revenueCatEvent) expiration() sql.NullTime {
	if e.ExpirationAtMs == nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: time.UnixMilli(*e.ExpirationAtMs).UTC(), Valid: true}
}

// refund: Premium taken back (refunded by the store or RevenueCat).
func (e revenueCatEvent) refund() bool {
	return e.Type == rcCancellation && e.CancelReason == "CUSTOMER_SUPPORT"
}

// forLife: bought once, without an end (the « À vie » package).
func (e revenueCatEvent) forLife() bool {
	return e.Type == rcNonRenewingPurchase && e.ExpirationAtMs == nil
}

// POST /v1/webhooks/revenuecat: believed only with the Authorization header
// set in RevenueCat. Answered once the event is kept: anything else than a
// 200 and RevenueCat sends it again later.
func (s *Server) revenueCatWebhook(c *gin.Context) {
	secret := s.config.RevenueCat.WebhookAuth
	if secret == "" {
		logFor(c).Warn("revenuecat webhook refused: REVENUECAT_WEBHOOK_AUTH is not set")
		c.JSON(http.StatusServiceUnavailable, NewErrorResponse(http.StatusServiceUnavailable,
			"UNAVAILABLE", fmt.Errorf("the webhook is not set up")))
		return
	}
	if subtle.ConstantTimeCompare([]byte(c.GetHeader("Authorization")), []byte(secret)) != 1 {
		logFor(c).Warn("revenuecat webhook refused: bad authorization")
		unauthorizedError(c)
		return
	}
	var body struct {
		Event revenueCatEvent `json:"event"`
	}
	data, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err == nil {
		err = json.Unmarshal(data, &body)
	}
	if err == nil && (body.Event.ID == "" || body.Event.Type == "") {
		err = errors.New("an event with an id and a type")
	}
	if err != nil {
		badRequestError(c, err)
		return
	}
	event := body.Event
	outcome, err := s.takeRevenueCatEvent(c, event)
	if errors.Is(err, db.ErrDuplicateEvent) {
		c.JSON(http.StatusOK, gin.H{"received": true, "duplicate": true})
		return
	}
	if err != nil {
		internalServerError(c, err)
		return
	}
	logFor(c).Info("revenuecat event", "id", event.ID, "type", event.Type,
		"customer", event.AppUserID, "environment", event.Environment, "store", event.Store, "outcome", outcome)
	c.JSON(http.StatusOK, gin.H{"received": true, "outcome": outcome})
}

// takeRevenueCatEvent keeps the event and what it changes, once.
func (s *Server) takeRevenueCatEvent(ctx context.Context, event revenueCatEvent) (string, error) {
	record := db.CreateRevenueCatEventParams{
		ID: event.ID, Type: event.Type, AppUserID: event.AppUserID, Environment: event.Environment,
		Store: event.Store, ProductID: event.ProductID, EventAt: event.at(),
	}
	// the other environment (the sandbox on the production, the real
	// purchases on the staging) is set aside, like the test events
	if event.Type == rcTest || event.Environment != s.config.RevenueCat.Environment {
		record.Outcome = rcIgnored
		if event.Type != rcTest {
			record.Outcome = rcOtherEnvironment
		}
		return record.Outcome, s.store.RevenueCatEventTx(ctx, nil,
			func(*db.Queries) (db.CreateRevenueCatEventParams, error) { return record, nil })
	}

	customers := append([]string{event.AppUserID, event.OriginalAppUserID}, event.Aliases...)
	if event.Type == rcTransfer {
		customers = append(append([]string{}, event.TransferredFrom...), event.TransferredTo...)
	}
	err := s.store.RevenueCatEventTx(ctx, customers, func(q *db.Queries) (db.CreateRevenueCatEventParams, error) {
		var err error
		if event.Type == rcTransfer {
			record.Outcome, record.UserID, err = s.transferStorePremium(ctx, q, event)
			return record, err
		}
		record.Outcome, record.UserID, err = s.applyStoreEvent(ctx, q, event)
		return record, err
	})
	if err == nil && record.Outcome == rcApplied {
		s.emailStorePremium(ctx, record.UserID.Int64, event)
	}
	return record.Outcome, err
}

// applyStoreEvent changes the Premium of the customer of [event].
func (s *Server) applyStoreEvent(ctx context.Context, q *db.Queries, event revenueCatEvent) (string, sql.NullInt64, error) {
	// the customer that is an account: the one of the event, or one of its
	// other names (bought before signing in, then signed in)
	customer := event.AppUserID
	var account sql.NullInt64
	for _, id := range append([]string{event.AppUserID, event.OriginalAppUserID}, event.Aliases...) {
		found, err := s.storeAccountOf(ctx, q, id)
		if err != nil {
			return "", account, err
		}
		if found.Valid {
			customer, account = id, found
			break
		}
	}
	if customer == "" {
		return rcUnknownCustomer, account, nil
	}
	row, err := q.GetStorePremium(ctx, customer)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", account, err
	}
	if !exists {
		row = db.StorePremium{AppUserID: customer, PeriodType: "NORMAL"}
	}
	next, outcome := nextStorePremium(row, exists, event)
	if outcome != rcApplied {
		return outcome, account, nil
	}
	next.UserID = account
	if err := saveStorePremium(ctx, q, next); err != nil {
		return "", account, err
	}
	// kept anyway (a TRANSFER may give it to an account later), but said
	if !account.Valid {
		return rcUnknownCustomer, account, nil
	}
	return rcApplied, account, nil
}

// nextStorePremium: [row] after [event] ([exists]: the customer had a row),
// and whether the event was applied. An event older than the last one
// applied (RevenueCat doesn't keep the order) changes nothing, except a
// purchase for life or a refund, which hold whenever they come.
func nextStorePremium(row db.StorePremium, exists bool, event revenueCatEvent) (db.StorePremium, string) {
	at := event.at()
	stale := exists && at.Before(row.LastEventAt)
	if stale && !event.forLife() && !event.refund() {
		return row, rcStale
	}
	expiration := event.expiration()
	switch event.Type {
	case rcInitialPurchase, rcRenewal:
		row.ProductID = sql.NullString{String: event.ProductID, Valid: event.ProductID != ""}
		row.PeriodType = periodType(event.PeriodType)
		row.ExpiresAt = expiration
		row.WillRenew = true
		row.BillingIssueAt = sql.NullTime{}
	case rcNonRenewingPurchase:
		if event.forLife() {
			row.LifetimeProductID = sql.NullString{String: event.ProductID, Valid: true}
		} else {
			row.ExpiresAt = later(row.ExpiresAt, expiration)
		}
	case rcProductChange, rcUncancellation:
		// the new product comes with the next RENEWAL
		row.WillRenew = true
	case rcSubscriptionExtended, rcTemporaryEntitlement:
		row.ExpiresAt = later(row.ExpiresAt, expiration)
	case rcCancellation:
		row.WillRenew = false
		if !event.refund() {
			break
		}
		if row.LifetimeProductID.Valid && row.LifetimeProductID.String == event.ProductID {
			row.LifetimeProductID = sql.NullString{}
			break
		}
		// refunded: over now (or at the end RevenueCat gives, if earlier)
		end := sql.NullTime{Time: at, Valid: true}
		if expiration.Valid && expiration.Time.Before(at) {
			end = expiration
		}
		if !row.ExpiresAt.Valid || end.Time.Before(row.ExpiresAt.Time) {
			row.ExpiresAt = end
		}
	case rcExpiration:
		// the purchase for life doesn't end
		if row.LifetimeProductID.Valid && row.LifetimeProductID.String == event.ProductID {
			break
		}
		if !expiration.Valid {
			expiration = sql.NullTime{Time: at, Valid: true}
		}
		row.ExpiresAt = expiration
		row.WillRenew = false
		row.BillingIssueAt = sql.NullTime{}
	case rcBillingIssue:
		row.BillingIssueAt = sql.NullTime{Time: at, Valid: true}
		// with a grace period, Premium lasts until its end
		if expiration.Valid {
			row.ExpiresAt = expiration
		}
	default:
		return row, rcIgnored
	}
	if event.Store != "" {
		row.Store = event.Store
	}
	row.Environment = event.Environment
	if !stale {
		row.LastEventAt = at
	}
	return row, rcApplied
}

// transferStorePremium: RevenueCat moved the purchases of the customers
// [event.TransferredFrom] to [event.TransferredTo] (a purchase restored on
// another account): their Premium goes with them.
func (s *Server) transferStorePremium(ctx context.Context, q *db.Queries, event revenueCatEvent) (string, sql.NullInt64, error) {
	// to the account among the new customers, else the first of them
	var to string
	var account sql.NullInt64
	for _, id := range event.TransferredTo {
		found, err := s.storeAccountOf(ctx, q, id)
		if err != nil {
			return "", account, err
		}
		if found.Valid {
			to, account = id, found
			break
		}
	}
	if to == "" && len(event.TransferredTo) > 0 {
		to = event.TransferredTo[0]
	}
	if to == "" {
		return rcIgnored, account, nil
	}
	at := event.at()
	for _, from := range event.TransferredFrom {
		if from == to {
			continue
		}
		moved, err := q.GetStorePremium(ctx, from)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", account, err
		}
		if err := q.DeleteStorePremium(ctx, from); err != nil {
			return "", account, err
		}
		target, err := q.GetStorePremium(ctx, to)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			target = moved
			target.AppUserID = to
		case err != nil:
			return "", account, err
		default:
			target = mergeStorePremium(target, moved)
		}
		target.UserID = account
		if at.After(target.LastEventAt) {
			target.LastEventAt = at
		}
		if err := saveStorePremium(ctx, q, target); err != nil {
			return "", account, err
		}
	}
	if !account.Valid {
		return rcUnknownCustomer, account, nil
	}
	return rcApplied, account, nil
}

// mergeStorePremium: what [to] has once [from] is added: the subscription
// that ends last, and the purchase for life of either.
func mergeStorePremium(to, from db.StorePremium) db.StorePremium {
	if from.ExpiresAt.Valid && (!to.ExpiresAt.Valid || from.ExpiresAt.Time.After(to.ExpiresAt.Time)) {
		to.ProductID, to.PeriodType, to.ExpiresAt = from.ProductID, from.PeriodType, from.ExpiresAt
		to.WillRenew, to.BillingIssueAt, to.Store = from.WillRenew, from.BillingIssueAt, from.Store
	}
	if !to.LifetimeProductID.Valid {
		to.LifetimeProductID = from.LifetimeProductID
	}
	if from.LastEventAt.After(to.LastEventAt) {
		to.LastEventAt = from.LastEventAt
	}
	return to
}

func saveStorePremium(ctx context.Context, q *db.Queries, row db.StorePremium) error {
	return q.SaveStorePremium(ctx, db.SaveStorePremiumParams{
		AppUserID: row.AppUserID, UserID: row.UserID, Store: row.Store, Environment: row.Environment,
		ProductID: row.ProductID, PeriodType: row.PeriodType, ExpiresAt: row.ExpiresAt,
		LifetimeProductID: row.LifetimeProductID, WillRenew: row.WillRenew,
		BillingIssueAt: row.BillingIssueAt, LastEventAt: row.LastEventAt,
	})
}

// storeAccountOf: the account a customer of RevenueCat is: "12", or on the
// staging "12-dev-<time>" (the dev app). Not an account: anonymous
// ($RCAnonymousID:…), a dev customer in production, an account deleted.
func (s *Server) storeAccountOf(ctx context.Context, q *db.Queries, customer string) (sql.NullInt64, error) {
	number, suffix, dev := strings.Cut(customer, "-dev-")
	if dev && (s.config.RevenueCat.Environment != utils.RevenueCatSandbox || !digits(suffix)) {
		return sql.NullInt64{}, nil
	}
	if !digits(number) {
		return sql.NullInt64{}, nil
	}
	id, err := strconv.ParseInt(number, 10, 64)
	if err != nil || id <= 0 {
		return sql.NullInt64{}, nil
	}
	exists, err := q.AccountExists(ctx, id)
	if err != nil || !exists {
		return sql.NullInt64{}, err
	}
	return sql.NullInt64{Int64: id, Valid: true}, nil
}

func digits(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func periodType(value string) string {
	if value == "" {
		return "NORMAL"
	}
	return value
}

func later(a, b sql.NullTime) sql.NullTime {
	if !a.Valid || (b.Valid && b.Time.After(a.Time)) {
		return b
	}
	return a
}

// ----- what the apps, the admin and the stats read -----

// storePremiumResponse: the Premium a member bought in a store.
type storePremiumResponse struct {
	// it gives Premium now
	Active bool `json:"active"`
	// app_store, play_store, test_store (the dev app)…
	Store     string `json:"store"`
	ProductID string `json:"product_id"`
	Lifetime  bool   `json:"lifetime"`
	// the end of the subscription (of the grace period after a billing issue)
	Until        *time.Time `json:"until"`
	WillRenew    bool       `json:"will_renew"`
	Trial        bool       `json:"trial"`
	BillingIssue bool       `json:"billing_issue"`
}

// storePremiumOf: what [userID] bought in the stores (for life first, else
// the subscription that ends last), nil when nothing.
func (s *Server) storePremiumOf(ctx context.Context, userID int64) (*storePremiumResponse, error) {
	rows, err := s.store.ListUserStorePremium(ctx, nullID(userID))
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	row := rows[0]
	now := time.Now()
	lifetime := row.LifetimeProductID.Valid
	running := row.ExpiresAt.Valid && row.ExpiresAt.Time.After(now)
	product := row.ProductID.String
	if lifetime {
		product = row.LifetimeProductID.String
	}
	premium := &storePremiumResponse{
		Active:    lifetime || running,
		Store:     strings.ToLower(row.Store),
		ProductID: product,
		Lifetime:  lifetime,
		Until:     timePtr(row.ExpiresAt),
	}
	if !lifetime {
		premium.WillRenew = row.WillRenew && running
		premium.Trial = row.PeriodType == "TRIAL" && running
		premium.BillingIssue = row.BillingIssueAt.Valid && running
	} else {
		premium.Until = nil
	}
	return premium, nil
}

// premiumSources: where the Premium of a member comes from now: "website"
// (bought on cmfi-connect.com), "offered" (by the admins, an invitation…), the
// store ("app_store", "play_store"…).
func premiumSources(server serverPremium, store *storePremiumResponse) []string {
	sources := []string{}
	if server.website {
		sources = append(sources, "website")
	}
	if server.offered {
		sources = append(sources, "offered")
	}
	if store != nil && store.Active {
		sources = append(sources, store.Store)
	}
	return sources
}

// logRevenueCatSetup says at the start whether the webhook can be believed.
func logRevenueCatSetup(cfg utils.RevenueCatConfig) {
	if cfg.WebhookAuth == "" {
		slog.Warn("REVENUECAT_WEBHOOK_AUTH is not set: the server doesn't know the Premium bought in the stores")
		return
	}
	slog.Info("revenuecat webhook", "environment", cfg.Environment)
}
