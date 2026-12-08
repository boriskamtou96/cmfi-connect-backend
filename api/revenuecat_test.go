package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const testRevenueCatAuth = "Bearer rc-test-secret"

type revenueCatWorld struct {
	router http.Handler
}

func newRevenueCatWorld(t *testing.T, environment string) revenueCatWorld {
	server, err := New(testStore, &utils.Config{
		Token:      utils.TokenConfig{SecretKey: strings.Repeat("k", 32), Duration: "15m"},
		RevenueCat: utils.RevenueCatConfig{WebhookAuth: testRevenueCatAuth, Environment: environment},
	})
	require.NoError(t, err)
	return revenueCatWorld{router: server.SetupRouter()}
}

// rcEvent: an event as RevenueCat sends it, for [customer], at [at].
func rcEvent(eventType, customer string, at time.Time, fields map[string]any) map[string]any {
	event := map[string]any{
		"id": uuid.NewString(), "type": eventType, "app_user_id": customer,
		"original_app_user_id": customer, "aliases": []string{customer},
		"product_id": "cmfi_premium_monthly", "period_type": "NORMAL",
		"store": "APP_STORE", "environment": "PRODUCTION",
		"event_timestamp_ms": at.UnixMilli(), "entitlement_ids": []string{"cmfi_connect_pro"},
		"subscriber_attributes": map[string]any{"$email": map[string]any{"value": "kept@nowhere.test"}},
	}
	for key, value := range fields {
		event[key] = value
	}
	return event
}

func ms(at time.Time) int64 { return at.UnixMilli() }

// post sends [event] with [auth]; the events are forgotten with the test.
func (w revenueCatWorld) post(t *testing.T, event map[string]any, auth string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(map[string]any{"api_version": "1.0", "event": event})
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/v1/webhooks/revenuecat", bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	if auth != "" {
		request.Header.Set("Authorization", auth)
	}
	recorder := httptest.NewRecorder()
	w.router.ServeHTTP(recorder, request)
	t.Cleanup(func() { runSQL(t, `DELETE FROM revenuecat_events WHERE id = $1`, event["id"]) })
	return recorder
}

// take sends [event] and gives what became of it.
func (w revenueCatWorld) take(t *testing.T, event map[string]any) string {
	t.Helper()
	response := w.post(t, event, testRevenueCatAuth)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var body struct {
		Outcome   string `json:"outcome"`
		Duplicate bool   `json:"duplicate"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	if body.Duplicate {
		return "duplicate"
	}
	return body.Outcome
}

type premiumStatus struct {
	Lifetime bool                  `json:"lifetime"`
	Until    *time.Time            `json:"until"`
	Store    *storePremiumResponse `json:"store"`
	Active   bool                  `json:"active"`
	Sources  []string              `json:"sources"`
}

func (w revenueCatWorld) status(t *testing.T, token string) premiumStatus {
	t.Helper()
	response := send(t, w.router, http.MethodGet, token, "/v1/premium/status", nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[premiumStatus](t, response)
}

// forgetCustomers removes the rows of customers that are no account (the
// accounts' rows go with them).
func forgetCustomers(t *testing.T, customers ...string) {
	t.Cleanup(func() {
		for _, customer := range customers {
			runSQL(t, `DELETE FROM store_premium WHERE app_user_id = $1`, customer)
		}
	})
}

func TestTheRevenueCatWebhookWantsItsAuthorization(t *testing.T) {
	world := newRevenueCatWorld(t, utils.RevenueCatProduction)
	event := rcEvent(rcTest, "nobody", time.Now(), nil)
	require.Equal(t, http.StatusUnauthorized, world.post(t, event, "").Code)
	require.Equal(t, http.StatusUnauthorized, world.post(t, event, "Bearer wrong").Code)
	require.Equal(t, http.StatusUnauthorized, world.post(t, event, "rc-test-secret").Code)
	// the test event of RevenueCat's dashboard is answered and set aside
	require.Equal(t, rcIgnored, world.take(t, event))

	// without a secret set, nothing is believed
	server, err := New(testStore, &utils.Config{Token: utils.TokenConfig{SecretKey: strings.Repeat("k", 32), Duration: "15m"}})
	require.NoError(t, err)
	closed := revenueCatWorld{router: server.SetupRouter()}
	require.Equal(t, http.StatusServiceUnavailable, closed.post(t, rcEvent(rcTest, "nobody", time.Now(), nil), "").Code)
	require.Equal(t, http.StatusServiceUnavailable, closed.post(t, rcEvent(rcTest, "nobody", time.Now(), nil), testRevenueCatAuth).Code)

	// an event without an id is refused
	broken := rcEvent(rcInitialPurchase, "1", time.Now(), nil)
	broken["id"] = ""
	require.Equal(t, http.StatusBadRequest, world.post(t, broken, testRevenueCatAuth).Code)
}

func TestASubscriptionBoughtInTheStoreReachesTheServer(t *testing.T) {
	world := newRevenueCatWorld(t, utils.RevenueCatProduction)
	boris := registerMember(t, world.router, nil)
	customer := fmt.Sprint(boris.ID)

	// nothing yet
	status := world.status(t, boris.Token)
	require.False(t, status.Active)
	require.Nil(t, status.Store)
	require.Empty(t, status.Sources)

	start := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	end := start.AddDate(0, 1, 0)
	purchase := rcEvent(rcInitialPurchase, customer, start, map[string]any{
		"period_type": "TRIAL", "expiration_at_ms": ms(end),
	})
	require.Equal(t, rcApplied, world.take(t, purchase))
	// RevenueCat sends it again: once only
	require.Equal(t, "duplicate", world.take(t, purchase))

	status = world.status(t, boris.Token)
	require.True(t, status.Active)
	require.Equal(t, []string{"app_store"}, status.Sources)
	// the website's Premium the apps read doesn't change
	require.False(t, status.Lifetime)
	require.Nil(t, status.Until)
	require.NotNil(t, status.Store)
	require.True(t, status.Store.Active)
	require.True(t, status.Store.Trial)
	require.True(t, status.Store.WillRenew)
	require.Equal(t, "cmfi_premium_monthly", status.Store.ProductID)
	require.WithinDuration(t, end, *status.Store.Until, time.Second)

	// cancelled: Premium until the end, not renewed
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcCancellation, customer, start.Add(time.Minute), map[string]any{
		"cancel_reason": "UNSUBSCRIBE", "expiration_at_ms": ms(end),
	})))
	status = world.status(t, boris.Token)
	require.True(t, status.Store.Active)
	require.False(t, status.Store.WillRenew)

	// an older event come late changes nothing
	require.Equal(t, rcStale, world.take(t, rcEvent(rcUncancellation, customer, start.Add(30*time.Second), nil)))
	require.False(t, world.status(t, boris.Token).Store.WillRenew)

	// a billing issue: Premium during the grace period
	grace := time.Now().Add(72 * time.Hour).Truncate(time.Millisecond)
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcBillingIssue, customer, start.Add(2*time.Minute), map[string]any{
		"expiration_at_ms": ms(grace),
	})))
	status = world.status(t, boris.Token)
	require.True(t, status.Store.Active)
	require.True(t, status.Store.BillingIssue)
	require.WithinDuration(t, grace, *status.Store.Until, time.Second)

	// expired: no Premium
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcExpiration, customer, start.Add(3*time.Minute), map[string]any{
		"expiration_at_ms": ms(start.Add(3 * time.Minute)),
	})))
	status = world.status(t, boris.Token)
	require.False(t, status.Active)
	require.False(t, status.Store.Active)
	require.False(t, status.Store.BillingIssue)
	require.Empty(t, status.Sources)

	// renewed later on Google Play
	renewedEnd := time.Now().AddDate(1, 0, 0).Truncate(time.Millisecond)
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcRenewal, customer, start.Add(4*time.Minute), map[string]any{
		"store": "PLAY_STORE", "product_id": "cmfi_premium_yearly", "expiration_at_ms": ms(renewedEnd),
	})))
	status = world.status(t, boris.Token)
	require.True(t, status.Active)
	require.Equal(t, []string{"play_store"}, status.Sources)
	require.Equal(t, "cmfi_premium_yearly", status.Store.ProductID)
	require.False(t, status.Store.Trial)

	// refunded: over at once
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcCancellation, customer, start.Add(5*time.Minute), map[string]any{
		"store": "PLAY_STORE", "product_id": "cmfi_premium_yearly", "cancel_reason": "CUSTOMER_SUPPORT",
		"expiration_at_ms": ms(renewedEnd),
	})))
	require.False(t, world.status(t, boris.Token).Active)
}

func TestPremiumForLifeFromTheStore(t *testing.T) {
	world := newRevenueCatWorld(t, utils.RevenueCatProduction)
	boris := registerMember(t, world.router, nil)
	customer := fmt.Sprint(boris.ID)
	start := time.Now().Add(-time.Hour)

	require.Equal(t, rcApplied, world.take(t, rcEvent(rcInitialPurchase, customer, start, map[string]any{
		"expiration_at_ms": ms(start.AddDate(0, 1, 0)),
	})))
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcNonRenewingPurchase, customer, start.Add(time.Minute), map[string]any{
		"product_id": "cmfi_premium_lifetime",
	})))
	// the monthly one ends: Premium stays, for life
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcExpiration, customer, start.Add(2*time.Minute), map[string]any{
		"expiration_at_ms": ms(start.Add(2 * time.Minute)),
	})))
	status := world.status(t, boris.Token)
	require.True(t, status.Active)
	require.True(t, status.Store.Lifetime)
	require.Nil(t, status.Store.Until)
	require.Equal(t, "cmfi_premium_lifetime", status.Store.ProductID)
	// the website's « for life » is not the store's
	require.False(t, status.Lifetime)

	// refunded, even if the refund comes before a later event
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcCancellation, customer, start.Add(90*time.Second), map[string]any{
		"product_id": "cmfi_premium_lifetime", "cancel_reason": "CUSTOMER_SUPPORT",
	})))
	require.False(t, world.status(t, boris.Token).Active)
}

func TestTheStoreEventsOfTheOtherEnvironmentAreSetAside(t *testing.T) {
	production := newRevenueCatWorld(t, utils.RevenueCatProduction)
	boris := registerMember(t, production.router, nil)
	customer := fmt.Sprint(boris.ID)
	dev := customer + "-dev-1731000000000"
	forgetCustomers(t, dev, "$RCAnonymousID:abc")
	end := time.Now().Add(time.Hour)

	// a sandbox purchase (TestFlight, Test Store) doesn't count in production
	require.Equal(t, rcOtherEnvironment, production.take(t, rcEvent(rcInitialPurchase, customer, time.Now(), map[string]any{
		"environment": "SANDBOX", "expiration_at_ms": ms(end),
	})))
	// nor a customer of the dev app
	require.Equal(t, rcUnknownCustomer, production.take(t, rcEvent(rcInitialPurchase, dev, time.Now(), map[string]any{
		"expiration_at_ms": ms(end),
	})))
	// nor an anonymous one
	require.Equal(t, rcUnknownCustomer, production.take(t, rcEvent(rcInitialPurchase, "$RCAnonymousID:abc", time.Now(), map[string]any{
		"expiration_at_ms": ms(end),
	})))
	require.False(t, production.status(t, boris.Token).Active)

	// on the staging, the dev app's customer is the account
	staging := newRevenueCatWorld(t, utils.RevenueCatSandbox)
	require.Equal(t, rcOtherEnvironment, staging.take(t, rcEvent(rcInitialPurchase, customer, time.Now(), map[string]any{
		"expiration_at_ms": ms(end),
	})))
	require.Equal(t, rcApplied, staging.take(t, rcEvent(rcInitialPurchase, dev, time.Now(), map[string]any{
		"environment": "SANDBOX", "store": "TEST_STORE", "expiration_at_ms": ms(end),
	})))
	status := staging.status(t, boris.Token)
	require.True(t, status.Active)
	require.Equal(t, []string{"test_store"}, status.Sources)
}

func TestAStorePurchaseRestoredOnAnotherAccountFollowsIt(t *testing.T) {
	world := newRevenueCatWorld(t, utils.RevenueCatProduction)
	boris := registerMember(t, world.router, nil)
	anna := registerMember(t, world.router, nil)
	start := time.Now().Add(-time.Hour)
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcInitialPurchase, fmt.Sprint(boris.ID), start, map[string]any{
		"expiration_at_ms": ms(start.AddDate(0, 1, 0)),
	})))
	require.True(t, world.status(t, boris.Token).Active)

	require.Equal(t, rcApplied, world.take(t, rcEvent(rcTransfer, "", start.Add(time.Minute), map[string]any{
		"transferred_from": []string{fmt.Sprint(boris.ID)}, "transferred_to": []string{fmt.Sprint(anna.ID)},
	})))
	require.False(t, world.status(t, boris.Token).Active)
	require.True(t, world.status(t, anna.Token).Active)

	// the next renewal comes for Anna
	require.Equal(t, rcApplied, world.take(t, rcEvent(rcRenewal, fmt.Sprint(anna.ID), start.Add(2*time.Minute), map[string]any{
		"expiration_at_ms": ms(start.AddDate(0, 2, 0)),
	})))
	status := world.status(t, anna.Token)
	require.True(t, status.Active)
	require.WithinDuration(t, start.AddDate(0, 2, 0), *status.Store.Until, time.Second)
	require.False(t, world.status(t, boris.Token).Active)
}

func TestTheAdminSeesTheStorePremium(t *testing.T) {
	world := newRevenueCatWorld(t, utils.RevenueCatProduction)
	admin := registerMember(t, world.router, nil)
	setRole(t, admin.ID, "admin")
	boris := registerMember(t, world.router, nil)

	before := decode[adminStatsResponse](t, send(t, world.router, http.MethodGet, admin.Token, "/v1/admin/stats", nil)).PremiumStore
	member := decode[adminMemberResponse](t, send(t, world.router, http.MethodGet, admin.Token, fmt.Sprintf("/v1/admin/members/%d", boris.ID), nil))
	require.Nil(t, member.StorePremium)

	require.Equal(t, rcApplied, world.take(t, rcEvent(rcInitialPurchase, fmt.Sprint(boris.ID), time.Now(), map[string]any{
		"store": "PLAY_STORE", "expiration_at_ms": ms(time.Now().AddDate(0, 1, 0)),
	})))
	after := decode[adminStatsResponse](t, send(t, world.router, http.MethodGet, admin.Token, "/v1/admin/stats", nil)).PremiumStore
	require.Equal(t, before.Active+1, after.Active)
	require.Equal(t, before.PlayStore+1, after.PlayStore)
	require.Equal(t, before.Renewing+1, after.Renewing)

	member = decode[adminMemberResponse](t, send(t, world.router, http.MethodGet, admin.Token, fmt.Sprintf("/v1/admin/members/%d", boris.ID), nil))
	require.NotNil(t, member.StorePremium)
	require.True(t, member.StorePremium.Active)
	require.Equal(t, "play_store", member.StorePremium.Store)
}

func TestNextStorePremiumKeepsTheLifetimeOutOfTheSubscription(t *testing.T) {
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	row := db.StorePremium{AppUserID: "12", PeriodType: "NORMAL"}
	row, outcome := nextStorePremium(row, false, revenueCatEvent{
		Type: rcNonRenewingPurchase, ProductID: "life", Store: "APP_STORE", Environment: "PRODUCTION",
		EventTimestampMs: at.UnixMilli(),
	})
	require.Equal(t, rcApplied, outcome)
	require.Equal(t, "life", row.LifetimeProductID.String)
	require.False(t, row.ExpiresAt.Valid)

	// an expiration of the lifetime product (there is none) changes nothing
	row, _ = nextStorePremium(row, true, revenueCatEvent{
		Type: rcExpiration, ProductID: "life", EventTimestampMs: at.Add(time.Minute).UnixMilli(),
	})
	require.True(t, row.LifetimeProductID.Valid)

	// an unknown event is set aside
	_, outcome = nextStorePremium(row, true, revenueCatEvent{Type: "SUBSCRIPTION_PAUSED", EventTimestampMs: at.Add(2 * time.Minute).UnixMilli()})
	require.Equal(t, rcIgnored, outcome)
}
