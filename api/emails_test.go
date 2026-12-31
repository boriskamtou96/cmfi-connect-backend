package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"image/color"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/brevo"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/mails"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/utils"
	"github.com/stretchr/testify/require"
)

const testBrevoToken = "brevo-test-token"

// fakeBrevo keeps what it is asked, like an account of Brevo.
type fakeBrevo struct {
	mu        sync.Mutex
	sent      []sentEmail
	contacts  map[string]map[string]any
	deleted   []string
	campaigns map[int64]*sentCampaign
	webhooks  []string
	lists     int64
	// refuse answers instead of the account (0: it doesn't)
	refuse func(method, path string) (int, string)
}

type sentEmail struct {
	To, Subject, HTML, Tag, Key string
}

type sentCampaign struct {
	Subject, HTML, Status string
	List                  int64
	Sends                 int
}

func (f *fakeBrevo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	data, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(data, &body)
	path := strings.TrimPrefix(r.URL.Path, "/v3")
	answer := func(status int, content any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(content)
	}
	if f.refuse != nil {
		if status, text := f.refuse(r.Method, path); status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, text)
			return
		}
	}
	var id int64
	switch {
	case path == "/smtp/email":
		to := body["to"].([]any)[0].(map[string]any)["email"].(string)
		f.sent = append(f.sent, sentEmail{
			To: to, Subject: body["subject"].(string), HTML: body["htmlContent"].(string),
			Tag: body["tags"].([]any)[0].(string), Key: body["headers"].(map[string]any)["idempotencyKey"].(string),
		})
		answer(201, map[string]string{"messageId": fmt.Sprintf("<%d@brevo>", len(f.sent))})
	case path == "/contacts" && r.Method == http.MethodPost:
		f.contacts[body["email"].(string)] = body
		answer(201, map[string]int{"id": len(f.contacts)})
	case path == "/contacts/lists":
		f.lists++
		answer(201, map[string]int64{"id": f.lists})
	case path == "/contacts/folders":
		answer(200, map[string]any{"folders": []map[string]any{{"id": 1, "name": "CMFI Connect"}}})
	case strings.HasPrefix(path, "/contacts/attributes/"):
		answer(201, nil)
	case strings.HasPrefix(path, "/contacts/") && r.Method == http.MethodPut:
		email := strings.TrimPrefix(path, "/contacts/")
		if f.contacts[email] == nil {
			answer(404, map[string]string{"code": "document_not_found"})
			return
		}
		f.contacts[email]["emailBlacklisted"] = body["emailBlacklisted"]
		w.WriteHeader(204)
	case strings.HasPrefix(path, "/contacts/") && r.Method == http.MethodDelete:
		f.deleted = append(f.deleted, strings.TrimPrefix(path, "/contacts/"))
		w.WriteHeader(204)
	case path == "/webhooks" && r.Method == http.MethodGet:
		answer(200, map[string]any{"webhooks": []any{}})
	case path == "/webhooks":
		f.webhooks = append(f.webhooks, body["type"].(string)+" "+body["url"].(string))
		answer(201, map[string]int{"id": 1})
	case path == "/emailCampaigns":
		list := body["recipients"].(map[string]any)["listIds"].([]any)[0].(float64)
		id = int64(len(f.campaigns) + 1)
		f.campaigns[id] = &sentCampaign{Subject: body["subject"].(string), HTML: body["htmlContent"].(string), Status: "draft", List: int64(list)}
		answer(201, map[string]int64{"id": id})
	case strings.HasSuffix(path, "/sendNow"):
		_, _ = fmt.Sscanf(path, "/emailCampaigns/%d/sendNow", &id)
		f.campaigns[id].Status = "sent"
		f.campaigns[id].Sends++
		w.WriteHeader(204)
	case strings.HasPrefix(path, "/emailCampaigns/"):
		_, _ = fmt.Sscanf(path, "/emailCampaigns/%d", &id)
		answer(200, map[string]any{
			"status": f.campaigns[id].Status,
			"statistics": map[string]any{"globalStats": map[string]int{
				"delivered": 2, "uniqueViews": 1, "uniqueClicks": 1, "unsubscriptions": 0, "hardBounces": 0, "softBounces": 0, "complaints": 0,
			}},
		})
	default:
		answer(404, map[string]string{"code": "document_not_found", "message": r.Method + " " + path})
	}
}

// to: the emails [address] received.
func (f *fakeBrevo) to(address string) []sentEmail {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := []sentEmail{}
	for _, email := range f.sent {
		if strings.EqualFold(email.To, address) {
			found = append(found, email)
		}
	}
	return found
}

// inList: the addresses of a list.
func (f *fakeBrevo) inList(list int64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := []string{}
	for address, contact := range f.contacts {
		if int64(contact["listIds"].([]any)[0].(float64)) == list {
			found = append(found, address)
		}
	}
	return found
}

type emailsWorld struct {
	server *Server
	router http.Handler
	brevo  *fakeBrevo
	worker *emailWorker
}

// newEmailsWorld empties the emails of the database: a disposable one only.
func newEmailsWorld(t *testing.T) emailsWorld {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("empties the emails: only on a disposable database (TEST_DATABASE_URL)")
	}
	for _, table := range []string{"emails", "email_preferences", "email_blocks", "email_contact_changes", "email_campaigns"} {
		runSQL(t, "DELETE FROM "+table)
	}
	fake := &fakeBrevo{contacts: map[string]map[string]any{}, campaigns: map[int64]*sentCampaign{}}
	account := httptest.NewServer(fake)
	t.Cleanup(account.Close)
	server, err := New(testStore, &utils.Config{
		Token:      utils.TokenConfig{SecretKey: strings.Repeat("k", 32), Duration: "15m"},
		Push:       utils.PushConfig{PublicURL: "https://api.example.test"},
		RevenueCat: utils.RevenueCatConfig{WebhookAuth: testRevenueCatAuth, Environment: utils.RevenueCatProduction},
		Pay: utils.PaymentsConfig{
			WajubWebhookSecret: testWebhookSecret, ReturnURL: "https://cmfi-connect.com/paiement",
			PremiumPrices: map[string]int64{"monthly": 1500, "lifetime": 50000}, PremiumCurrency: "XAF",
		},
		Email: utils.EmailConfig{
			APIKey: "key-test", URL: account.URL, WebhookToken: testBrevoToken,
			Sender: "contact@cmfi-connect.com", SenderName: "CMFI Connect",
			DailyLimit: 300, CampaignDaily: 200, SiteURL: "https://cmfi-connect.com",
		},
	})
	require.NoError(t, err)
	worker := server.newEmailWorker()
	worker.contactPause = 0
	return emailsWorld{server: server, router: server.SetupRouter(), brevo: fake, worker: worker}
}

func address() string { return strings.ToLower(uniqueName()) + "@example.test" }

// member registers someone with an address, and forgets the welcome email.
func (w emailsWorld) member(t *testing.T, news bool) member {
	t.Helper()
	m := registerMember(t, w.router, map[string]string{"email": address()})
	if news {
		w.answerNews(t, m, true)
	}
	runSQL(t, `DELETE FROM emails WHERE user_id = $1`, m.ID)
	return m
}

func (w emailsWorld) answerNews(t *testing.T, m member, news bool) {
	t.Helper()
	response := send(t, w.router, http.MethodPut, m.Token, "/v1/users/me/email-preferences", map[string]bool{"news": news})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, news, decode[emailPreferencesResponse](t, response).News)
}

// turn: a turn of the worker, the emails that wait for their time included.
func (w emailsWorld) turn(t *testing.T) {
	t.Helper()
	runSQL(t, `UPDATE emails SET send_after = now() WHERE status = 'pending' AND kind <> 'test'`)
	w.worker.turn(context.Background())
}

func (w emailsWorld) event(t *testing.T, fields map[string]any) {
	t.Helper()
	response := send(t, w.router, http.MethodPost, testBrevoToken, "/v1/webhooks/brevo", fields)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
}

func one[T any](t *testing.T, query string, args ...any) T {
	t.Helper()
	conn, err := sql.Open(dbDriver, testDSN())
	require.NoError(t, err)
	defer conn.Close()
	var value T
	require.NoError(t, conn.QueryRowContext(context.Background(), query, args...).Scan(&value))
	return value
}

func statusOf(t *testing.T, m member, kind string) string {
	t.Helper()
	return one[string](t, `SELECT status FROM emails WHERE user_id = $1 AND kind = $2`, m.ID, kind)
}

// ----- the automatic emails -----

func TestAWelcomeEmailLeavesOnceAFewMinutesLater(t *testing.T) {
	w := newEmailsWorld(t)
	to := address()
	m := registerMember(t, w.router, map[string]string{"email": " " + strings.ToUpper(to), "first_name": "Grâce"})

	w.worker.turn(context.Background())
	require.Empty(t, w.brevo.to(to), "not before the phone is registered")

	w.turn(t)
	w.turn(t)
	received := w.brevo.to(to)
	require.Len(t, received, 1)
	require.Equal(t, mails.Welcome, received[0].Tag)
	require.Contains(t, received[0].Subject, "Grâce")
	require.Contains(t, received[0].HTML, "https://cmfi-connect.com/news?")
	require.Equal(t, "sent", statusOf(t, m, mails.Welcome))

	w.event(t, map[string]any{"event": "delivered", "email": to, "message-id": "<1@brevo>"})
	require.Equal(t, "delivered", statusOf(t, m, mails.Welcome))
}

func TestTheBoxOfTheSignUpIsKept(t *testing.T) {
	w := newEmailsWorld(t)
	to := address()
	response := send(t, w.router, http.MethodPost, "", "/v1/users/register", map[string]any{
		"first_name": uniqueName(), "last_name": uniqueName(), "hash_password": "Secret123",
		"phone_number": fmt.Sprintf("+23765%07d", time.Now().UnixNano()%10_000_000), "email": to, "news": true,
	})
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	id := decode[BaseUserResponse](t, response).User.ID
	t.Cleanup(func() { _ = testStore.DeleteUser(context.Background(), id) })

	require.Equal(t, "signup", one[string](t, `SELECT source FROM email_preferences WHERE user_id = $1 AND news`, id))
	w.turn(t)
	// already said: the email doesn't ask
	require.NotContains(t, w.brevo.to(to)[0].HTML, "/news?")
}

func TestAnUntickedBoxIsNotAnAnswer(t *testing.T) {
	w := newEmailsWorld(t)
	m := registerMember(t, w.router, map[string]string{"email": address()})
	response := decode[emailPreferencesResponse](t, send(t, w.router, http.MethodGet, m.Token, "/v1/users/me/email-preferences", nil))
	require.False(t, response.News)
	require.False(t, response.Answered)
	require.NotEmpty(t, response.Address)
}

func TestTheWelcomeEmailDoesNotAskAgainAfterANo(t *testing.T) {
	w := newEmailsWorld(t)
	m := registerMember(t, w.router, map[string]string{"email": address()})
	response := send(t, w.router, http.MethodPut, m.Token, "/v1/users/me/email-preferences", map[string]any{"news": false})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	w.turn(t)
	require.Len(t, w.brevo.to(m.Email), 1)
	require.NotContains(t, w.brevo.to(m.Email)[0].HTML, "/news?")
}

func TestNothingIsQueuedWithoutBrevo(t *testing.T) {
	w := newEmailsWorld(t)
	router := newTestRouter(t)
	registerMember(t, router, map[string]string{"email": address()})
	require.Zero(t, one[int](t, `SELECT count(*) FROM emails`))
	require.Empty(t, w.brevo.sent)
}

func TestNoEmailWithoutAUsableAddress(t *testing.T) {
	w := newEmailsWorld(t)
	none := registerMember(t, w.router, nil)
	typo := registerMember(t, w.router, map[string]string{"email": "grace.example"})
	refused := registerMember(t, w.router, map[string]string{"email": address()})
	w.event(t, map[string]any{"event": "hard_bounce", "email": strings.ToUpper(refused.Email)})
	w.turn(t)
	require.Empty(t, w.brevo.sent)
	for _, m := range []member{none, typo, refused} {
		require.Equal(t, "skipped", statusOf(t, m, mails.Welcome))
	}
}

func TestTheStagingOnlyWritesToItsAddresses(t *testing.T) {
	w := newEmailsWorld(t)
	tester, other := registerMember(t, w.router, map[string]string{"email": address()}), registerMember(t, w.router, map[string]string{"email": address()})
	w.server.config.Email.OnlyTo = []string{strings.ToUpper(tester.Email)}
	w.turn(t)
	require.Len(t, w.brevo.to(tester.Email), 1)
	require.Empty(t, w.brevo.to(other.Email))
	require.Equal(t, "skipped", statusOf(t, other, mails.Welcome))
}

func TestAnEmailWithoutAnswerIsTriedAgainWithItsKey(t *testing.T) {
	w := newEmailsWorld(t)
	m := registerMember(t, w.router, map[string]string{"email": address()})
	w.brevo.refuse = func(_, path string) (int, string) {
		if path == "/smtp/email" {
			return 503, ""
		}
		return 0, ""
	}
	w.turn(t)
	require.Equal(t, "pending", statusOf(t, m, mails.Welcome))
	key := one[string](t, `SELECT send_key FROM emails WHERE user_id = $1`, m.ID)
	w.brevo.refuse = nil
	w.turn(t)
	require.Equal(t, key, w.brevo.to(m.Email)[0].Key)

	// too late: Brevo forgot the key, once more could be twice
	late := registerMember(t, w.router, map[string]string{"email": address()})
	runSQL(t, `UPDATE emails SET first_try_at = now() - interval '26 minutes', attempts = 5 WHERE user_id = $1`, late.ID)
	w.turn(t)
	require.Empty(t, w.brevo.to(late.Email))
	require.Equal(t, "failed", statusOf(t, late, mails.Welcome))
}

func TestWithoutCreditsTheEmailsWait(t *testing.T) {
	w := newEmailsWorld(t)
	m := registerMember(t, w.router, map[string]string{"email": address()})
	w.brevo.refuse = func(string, string) (int, string) {
		return 402, `{"code":"not_enough_credits","message":"no credits"}`
	}
	w.turn(t)
	w.turn(t)
	require.Equal(t, "pending", statusOf(t, m, mails.Welcome))
	require.Zero(t, one[int](t, `SELECT attempts FROM emails WHERE user_id = $1`, m.ID))
	w.brevo.refuse = nil
	w.turn(t)
	require.Len(t, w.brevo.to(m.Email), 1)
}

func TestTheDayHasALimitAndTheUrgentGoesFirst(t *testing.T) {
	w := newEmailsWorld(t)
	w.server.config.Email.DailyLimit = 2
	first := registerMember(t, w.router, map[string]string{"email": address()})
	second := registerMember(t, w.router, map[string]string{"email": address()})
	response := send(t, w.router, http.MethodPut, second.Token, "/v1/users/me/password",
		map[string]string{"current_password": "Secret123", "password": "Another123"})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	w.turn(t)
	w.turn(t)
	require.Len(t, w.brevo.sent, 2)
	require.Equal(t, mails.Password, w.brevo.sent[0].Tag)
	require.NotContains(t, w.brevo.sent[0].HTML, "Another123")
	require.Len(t, w.brevo.to(first.Email), 1)
	require.Equal(t, "pending", statusOf(t, second, mails.Welcome))

	// the next day
	runSQL(t, `UPDATE emails SET sent_at = sent_at - interval '25 hours'`)
	w.turn(t)
	require.Equal(t, "sent", statusOf(t, second, mails.Welcome))
}

func TestAPasswordGivenByAnAdminIsTold(t *testing.T) {
	w := newEmailsWorld(t)
	admin := staffAdmin(t, w.router)
	m := w.member(t, false)
	response := send(t, w.router, http.MethodPost, admin.Token, fmt.Sprintf("/v1/admin/members/%d/password", m.ID), nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	w.turn(t)
	require.Equal(t, mails.Password, w.brevo.to(m.Email)[0].Tag)
	require.NotContains(t, w.brevo.to(m.Email)[0].HTML, decode[temporaryPasswordResponse](t, response).TemporaryPassword)
}

func TestAPaymentIsFollowedByItsEmail(t *testing.T) {
	w := newEmailsWorld(t)
	payments := paymentsWorld{server: w.server, router: w.router, money: newFakeMoney()}
	w.server.money = payments.money
	m := w.member(t, false)

	premium := payments.pay(t, m.Token, "/v1/premium/payments", map[string]any{"plan": "monthly", "phone_number": "+237670000009"})
	gift := payments.pay(t, m.Token, "/v1/donations", map[string]any{"amount": 2500, "phone_number": "+237670000009"})
	t.Cleanup(func() { runSQL(t, `DELETE FROM payments WHERE id IN ($1, $2)`, premium.ID, gift.ID) })
	w.turn(t)
	require.Empty(t, w.brevo.to(m.Email), "nothing before the money")

	for range 2 {
		payments.notify(t, "payment.completed", premium.ID, map[string]any{"amount": 1500})
		payments.notify(t, "payment.completed", gift.ID, map[string]any{"amount": 2500})
	}
	w.turn(t)
	received := w.brevo.to(m.Email)
	require.Len(t, received, 2)
	kinds := map[string]string{received[0].Tag: received[0].HTML, received[1].Tag: received[1].HTML}
	require.Contains(t, kinds[mails.Premium], strings.ToUpper(premium.ID[:8]))
	require.Contains(t, kinds[mails.Receipt], strings.ToUpper(gift.ID[:8]))
}

func TestATicketSaysTheEventAsItIsNow(t *testing.T) {
	w := newEmailsWorld(t)
	payments := paymentsWorld{server: w.server, router: w.router, money: newFakeMoney()}
	w.server.money = payments.money
	admin, m := w.member(t, false), w.member(t, false)
	setRole(t, admin.ID, roleAdmin)
	start := time.Date(time.Now().Year()+1, 3, 26, 15, 0, 0, 0, time.UTC)
	details := map[string]any{
		"title": "Croisade " + uniqueName(), "price_amount": 5000, "starts_at": start, "ends_at": start.AddDate(0, 0, 2), "venue": "Stade",
	}
	moved, gone := createEvent(t, w.router, admin.Token, details), createEvent(t, w.router, admin.Token, details)
	for _, event := range []eventResponse{moved, gone} {
		payment := payments.pay(t, m.Token, eventPath(event, "/payments"), map[string]any{"people": 2, "phone_number": "+237670000009"})
		payments.notify(t, "payment.completed", payment.ID, map[string]any{"amount": 10000})
		t.Cleanup(func() { runSQL(t, `DELETE FROM payments WHERE id = $1`, payment.ID) })
	}
	// between the payment and the email
	runSQL(t, `UPDATE events SET venue = 'Palais des sports' WHERE id = $1`, moved.ID)
	runSQL(t, `UPDATE payments SET event_id = NULL WHERE event_id = $1`, gone.ID)
	runSQL(t, `DELETE FROM events WHERE id = $1`, gone.ID)

	w.turn(t)
	received := w.brevo.to(m.Email)
	require.Len(t, received, 2)
	byEvent := map[bool]string{}
	for _, email := range received {
		require.Equal(t, mails.Receipt, email.Tag)
		require.Contains(t, email.HTML, "10 000\u00a0FCFA")
		byEvent[strings.Contains(email.HTML, fmt.Sprintf("events%%2F%d", moved.ID))] = email.HTML
	}
	require.Len(t, byEvent, 2)
	// 3 PM in Greenwich is 4 PM in Yaoundé
	for _, said := range []string{">26</p>", "16 h", "Palais des sports, Yaoundé", m.FirstName + " "} {
		require.Contains(t, byEvent[true], said)
	}
	require.NotContains(t, byEvent[true], "Stade")
	require.Contains(t, byEvent[false], gone.Title)
	require.NotContains(t, byEvent[false], "Stade")
}

func TestThePremiumOfAStoreIsWelcomedOnce(t *testing.T) {
	w := newEmailsWorld(t)
	stores := revenueCatWorld{router: w.router}
	m := w.member(t, false)
	customer, start := fmt.Sprint(m.ID), time.Now().Add(-time.Minute)
	bought := rcEvent(rcInitialPurchase, customer, start, map[string]any{
		"product_id": "cmfi_premium_yearly", "period_type": "TRIAL", "expiration_at_ms": ms(start.AddDate(0, 1, 0)),
	})
	stores.post(t, bought, testRevenueCatAuth)
	stores.post(t, bought, testRevenueCatAuth)
	stores.post(t, rcEvent(rcRenewal, customer, start.Add(time.Second), map[string]any{
		"product_id": "cmfi_premium_yearly", "expiration_at_ms": ms(start.AddDate(1, 1, 0)),
	}), testRevenueCatAuth)
	w.turn(t)
	received := w.brevo.to(m.Email)
	require.Len(t, received, 1)
	require.Contains(t, received[0].HTML, "App Store")
}

func TestStorePlan(t *testing.T) {
	for product, plan := range map[string]string{
		"cmfi_premium_monthly": "monthly", "cmfi_premium_6_months": "six_month", "cmfi_premium_six_month": "six_month",
		"cmfi_premium_yearly": "yearly", "cmfi_premium_annual:annual": "yearly", "cmfi_premium_lifetime": "lifetime", "other": "",
	} {
		require.Equal(t, plan, storePlan(product), product)
	}
}

func TestAPremiumAboutToEndIsSaidOnce(t *testing.T) {
	w := newEmailsWorld(t)
	premiumUntil := func(m member, days int) {
		runSQL(t, `INSERT INTO payments (id, user_id, purpose, premium_plan, amount, currency, phone_number, provider, status, settled_at, premium_until)
			VALUES (gen_random_uuid(), $1, 'premium', 'monthly', 1500, 'XAF', '+237670000009', 'MTN_MOMO_CMR', 'completed', now(), now() + make_interval(days => $2))`, m.ID, days)
		t.Cleanup(func() { runSQL(t, `DELETE FROM payments WHERE user_id = $1`, m.ID) })
	}
	soon, later, renewing := w.member(t, false), w.member(t, false), w.member(t, false)
	premiumUntil(soon, 2)
	premiumUntil(later, 10)
	premiumUntil(renewing, 2)
	runSQL(t, `INSERT INTO premium_renewals (user_id, plan, phone_number, provider, period_end) VALUES ($1, 'monthly', '+237670000009', 'MTN_MOMO_CMR', now() + interval '2 days')`, renewing.ID)

	w.turn(t)
	w.worker.endingsAt = time.Time{}
	w.turn(t)
	require.Len(t, w.brevo.to(soon.Email), 1)
	require.Equal(t, mails.PremiumEnding, w.brevo.to(soon.Email)[0].Tag)
	require.Empty(t, w.brevo.to(later.Email))
	require.Empty(t, w.brevo.to(renewing.Email))
}

// ----- yes or no -----

var newsLink = regexp.MustCompile(`https://cmfi-connect\.com/news\?([^"]+)`)

func TestTheButtonOfTheWelcomeEmailSaysYes(t *testing.T) {
	w := newEmailsWorld(t)
	m := registerMember(t, w.router, map[string]string{"email": address()})
	w.turn(t)
	link := newsLink.FindStringSubmatch(w.brevo.to(m.Email)[0].HTML)
	require.Len(t, link, 2)
	query := strings.ReplaceAll(link[1], "&amp;", "&")
	values, err := url.ParseQuery(query)
	require.NoError(t, err)

	news := func() bool {
		response := send(t, w.router, http.MethodGet, "", "/v1/emails/news?"+query, nil)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		return decode[newsResponse](t, response).News
	}
	require.False(t, news(), "opening the link answers nothing")
	for _, answer := range []bool{true, false} {
		response := send(t, w.router, http.MethodPost, "", "/v1/emails/news", map[string]any{"m": m.ID, "k": values.Get("k"), "news": answer})
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.Equal(t, answer, news())
	}

	other := w.member(t, false)
	forged := send(t, w.router, http.MethodPost, "", "/v1/emails/news", map[string]any{"m": other.ID, "k": values.Get("k"), "news": true})
	require.Equal(t, http.StatusNotFound, forged.Code, forged.Body.String())
	unsaid := send(t, w.router, http.MethodPost, "", "/v1/emails/news", map[string]any{"m": m.ID, "k": values.Get("k")})
	require.Equal(t, http.StatusBadRequest, unsaid.Code, unsaid.Body.String())
}

func TestTheBrevoWebhookWantsItsToken(t *testing.T) {
	w := newEmailsWorld(t)
	for _, wrong := range []string{"", "other"} {
		response := send(t, w.router, http.MethodPost, wrong, "/v1/webhooks/brevo", map[string]string{"event": "spam"})
		require.Equal(t, http.StatusUnauthorized, response.Code)
	}
	w.server.config.Email.WebhookToken = ""
	response := send(t, w.router, http.MethodPost, "", "/v1/webhooks/brevo", map[string]string{"event": "spam"})
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
}

func TestLeavingTheNewsAndComingBack(t *testing.T) {
	w := newEmailsWorld(t)
	m := w.member(t, true)
	w.brevo.contacts[m.Email] = map[string]any{"emailBlacklisted": true}
	preferences := func() emailPreferencesResponse {
		return decode[emailPreferencesResponse](t, send(t, w.router, http.MethodGet, m.Token, "/v1/users/me/email-preferences", nil))
	}
	w.event(t, map[string]any{"event": "unsubscribe", "email": m.Email, "camp_id": 4})
	require.False(t, preferences().News)
	require.True(t, preferences().Answered)

	w.answerNews(t, m, true)
	w.turn(t)
	require.Equal(t, false, w.brevo.contacts[m.Email]["emailBlacklisted"])
	w.answerNews(t, m, false)
	w.turn(t)
	require.Equal(t, true, w.brevo.contacts[m.Email]["emailBlacklisted"])

	// a complaint: nothing goes there any more
	w.answerNews(t, m, true)
	w.event(t, map[string]any{"event": "spam", "email": m.Email})
	require.False(t, preferences().News)
	send(t, w.router, http.MethodPut, m.Token, "/v1/users/me/password", map[string]string{"current_password": "Secret123", "password": "Another123"})
	w.turn(t)
	require.Empty(t, w.brevo.to(m.Email))
}

func TestBrevoForgetsADeletedAccount(t *testing.T) {
	w := newEmailsWorld(t)
	m := w.member(t, true)
	response := send(t, w.router, http.MethodDelete, m.Token, "/v1/users/me", map[string]string{"password": "Secret123"})
	require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	w.turn(t)
	require.Equal(t, []string{m.Email}, w.brevo.deleted)
	require.Zero(t, one[int](t, `SELECT count(*) FROM email_contact_changes`))
}

func TestTheAccountOfBrevoIsPreparedOnce(t *testing.T) {
	w := newEmailsWorld(t)
	w.turn(t)
	w.turn(t)
	require.Equal(t, []string{
		"transactional https://api.example.test/v1/webhooks/brevo", "marketing https://api.example.test/v1/webhooks/brevo",
	}, w.brevo.webhooks)
}

// ----- the campaigns -----

func campaignText(fields map[string]any) map[string]any {
	campaign := map[string]any{
		"subject": "La convention  approche", "title": "Bonjour {prenom}", "body": "Rendez-vous le **12 mars**.\n\n<script>non</script>",
		"button_label": "Je m'inscris", "button_url": "https://cmfi-connect.com/open?to=events/1", "language": "fr",
	}
	for key, value := range fields {
		campaign[key] = value
	}
	return campaign
}

func (w emailsWorld) campaign(t *testing.T, admin member, fields map[string]any) emailCampaignResponse {
	t.Helper()
	response := send(t, w.router, http.MethodPost, admin.Token, "/v1/admin/emails/campaigns", campaignText(fields))
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	return decode[emailCampaignResponse](t, response)
}

func (w emailsWorld) act(t *testing.T, admin member, id int64, action string) *httptest.ResponseRecorder {
	t.Helper()
	return send(t, w.router, http.MethodPost, admin.Token, fmt.Sprintf("/v1/admin/emails/campaigns/%d/%s", id, action), nil)
}

func (w emailsWorld) read(t *testing.T, admin member, id int64) emailCampaignResponse {
	t.Helper()
	return decode[emailCampaignResponse](t, send(t, w.router, http.MethodGet, admin.Token, fmt.Sprintf("/v1/admin/emails/campaigns/%d", id), nil))
}

func TestACampaignIsWrittenCheckedAndTried(t *testing.T) {
	w := newEmailsWorld(t)
	admin := w.member(t, false)
	setRole(t, admin.ID, roleAdmin)
	for name, fields := range map[string]map[string]any{
		"no subject":         {"subject": " "},
		"no text":            {"body": ""},
		"a script as button": {"button_url": "javascript:alert(1)"},
		"half a button":      {"button_label": ""},
		"unknown language":   {"language": "xx"},
		"unknown image":      {"image_id": 999999999},
		"a long subject":     {"subject": strings.Repeat("é", 151)},
	} {
		response := send(t, w.router, http.MethodPost, admin.Token, "/v1/admin/emails/campaigns", campaignText(fields))
		require.Equal(t, http.StatusBadRequest, response.Code, name)
	}

	draft := w.campaign(t, admin, map[string]any{"audience": map[string]string{"country": "cm"}})
	require.Equal(t, "draft", draft.Status)
	require.Equal(t, "La convention approche", draft.Subject)
	require.Equal(t, "CM", draft.Audience.Country)
	response := send(t, w.router, http.MethodPut, admin.Token, fmt.Sprintf("/v1/admin/emails/campaigns/%d", draft.ID), campaignText(map[string]any{"subject": "Bientôt, {prenom}"}))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	preview := decode[emailPreviewResponse](t, send(t, w.router, http.MethodPost, admin.Token, "/v1/admin/emails/preview", campaignText(nil)))
	require.Contains(t, preview.HTML, "Bonjour "+admin.FirstName)
	require.NotContains(t, preview.HTML, "<script>")

	tried := w.act(t, admin, draft.ID, "test")
	require.Equal(t, http.StatusOK, tried.Code, tried.Body.String())
	received := w.brevo.to(admin.Email)
	require.Len(t, received, 1)
	require.Equal(t, "[Test] Bientôt, "+admin.FirstName, received[0].Subject)

	deleted := send(t, w.router, http.MethodDelete, admin.Token, fmt.Sprintf("/v1/admin/emails/campaigns/%d", draft.ID), nil)
	require.Equal(t, http.StatusNoContent, deleted.Code)
	require.Equal(t, http.StatusNotFound, w.act(t, admin, draft.ID, "send").Code)
}

// chosenContent: two teachings and an event with its poster and its program.
func (w emailsWorld) chosenContent(t *testing.T, admin member) (eventResponse, []teachingResponse) {
	t.Helper()
	files := newTestRouter(t)
	image := decode[mediaResponse](t, upload(t, files, admin.Token, pngBytes(t, 40, 50, color.White)))
	audio := decode[teachingAudioResponse](t, uploadAudio(t, files, admin.Token, "x.mp3", mp3Bytes))
	teachings := make([]teachingResponse, 2)
	for i := range teachings {
		teachings[i] = createTeachingFor(t, w.router, admin.Token, map[string]any{
			"title": "Prier " + uniqueName(), "speaker": "Paul Mbarga", "category": "Prière", "audio_id": audio.ID,
			"duration_seconds": 2520, "published": true,
		})
	}
	start := time.Date(time.Now().Year()+1, 3, 26, 15, 0, 0, 0, time.UTC)
	event := createEvent(t, w.router, admin.Token, map[string]any{
		"title": "Croisade " + uniqueName(), "starts_at": start, "ends_at": start.AddDate(0, 0, 2), "venue": "Palais des sports",
		"poster_id": image.ID, "theme": "La résurrection et la vie", "theme_verse": "Jean 11:25",
	})
	program := send(t, w.router, http.MethodPut, admin.Token, adminEventPath(event, "/sessions"), map[string]any{
		"sessions": []map[string]any{{"starts_at": start, "ends_at": start.Add(2 * time.Hour), "title": "Ouverture", "speaker": "Pasteur A."}},
	})
	require.Equal(t, http.StatusOK, program.Code, program.Body.String())
	return event, teachings
}

func (w emailsWorld) preview(t *testing.T, admin member, fields map[string]any) string {
	t.Helper()
	response := send(t, w.router, http.MethodPost, admin.Token, "/v1/admin/emails/preview", campaignText(fields))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return html.UnescapeString(decode[emailPreviewResponse](t, response).HTML)
}

func TestACampaignAboutAnEventFillsItself(t *testing.T) {
	w := newEmailsWorld(t)
	admin := w.member(t, false)
	setRole(t, admin.ID, roleAdmin)
	event, teachings := w.chosenContent(t, admin)
	hidden := createEvent(t, w.router, admin.Token, map[string]any{"status": "draft"})

	write := map[string]any{"template": "event", "event_id": event.ID, "title": "", "button_label": "", "button_url": ""}
	for name, fields := range map[string]map[string]any{
		"no event":          {"event_id": 0},
		"a draft":           {"event_id": hidden.ID},
		"an unknown one":    {"event_id": 999999999},
		"an unknown model":  {"template": "poster"},
		"a script to press": {"button_label": "Oui", "button_url": "javascript:alert(1)"},
	} {
		wrong := maps.Clone(write)
		maps.Copy(wrong, fields)
		response := send(t, w.router, http.MethodPost, admin.Token, "/v1/admin/emails/campaigns", campaignText(wrong))
		require.Equal(t, http.StatusBadRequest, response.Code, name)
	}

	// what only the news show is forgotten
	write["teaching_ids"], write["event_ids"] = []int64{teachings[0].ID}, []int64{event.ID}
	draft := w.campaign(t, admin, write)
	require.Equal(t, "event", draft.Template)
	require.Equal(t, event.ID, *draft.EventID)
	require.Equal(t, event.Title, draft.Title)
	require.Empty(t, draft.TeachingIDs)
	require.Empty(t, draft.EventIDs)

	page := w.preview(t, admin, write)
	for _, said := range []string{
		event.Title + "</h1>", "Du 26 au 28 mars", "Palais des sports, Yaoundé", "https://api.example.test/v1/media/", "Ouverture",
		"De 16 h à 18 h, Pasteur A.", "La résurrection et la vie", "Jean 11:25", "Voir l'évènement", fmt.Sprintf("events%%2F%d", event.ID),
	} {
		require.Contains(t, page, said)
	}

	// cancelled since: the text goes, not the dates
	runSQL(t, `UPDATE events SET status = 'cancelled' WHERE id = $1`, event.ID)
	page = w.preview(t, admin, map[string]any{"template": "event", "event_id": event.ID})
	require.Contains(t, page, "Rendez-vous le")
	require.NotContains(t, page, "Palais des sports")
	// deleted: the campaign stays
	runSQL(t, `DELETE FROM events WHERE id = $1`, event.ID)
	left := w.read(t, admin, draft.ID)
	require.Nil(t, left.EventID)
	require.Equal(t, event.Title, left.Title)
	tried := w.act(t, admin, draft.ID, "test")
	require.Equal(t, http.StatusOK, tried.Code, tried.Body.String())
	require.Contains(t, w.brevo.to(admin.Email)[0].HTML, event.Title)
}

func TestTheNewsOfTheMonthShowWhatIsStillPublished(t *testing.T) {
	w := newEmailsWorld(t)
	admin, reader := w.member(t, false), w.member(t, true)
	setRole(t, admin.ID, roleAdmin)
	event, teachings := w.chosenContent(t, admin)
	hidden := createEvent(t, w.router, admin.Token, map[string]any{"status": "draft"})

	write := map[string]any{
		"template": "news", "title": "Les nouvelles de mars", "event_id": event.ID,
		"teaching_ids": []int64{teachings[1].ID, teachings[0].ID, teachings[1].ID}, "event_ids": []int64{event.ID},
	}
	for name, fields := range map[string]map[string]any{
		"no title":            {"title": ""},
		"a draft":             {"event_ids": []int64{hidden.ID}},
		"four events":         {"event_ids": []int64{1, 2, 3, 4}},
		"three teachings":     {"teaching_ids": []int64{1, 2, 3}},
		"an unknown teaching": {"teaching_ids": []int64{999999999}},
	} {
		wrong := maps.Clone(write)
		maps.Copy(wrong, fields)
		response := send(t, w.router, http.MethodPost, admin.Token, "/v1/admin/emails/campaigns", campaignText(wrong))
		require.Equal(t, http.StatusBadRequest, response.Code, name)
	}

	draft := w.campaign(t, admin, write)
	require.Nil(t, draft.EventID)
	require.Equal(t, []int64{teachings[1].ID, teachings[0].ID}, draft.TeachingIDs)
	require.Equal(t, []int64{event.ID}, draft.EventIDs)
	page := w.preview(t, admin, write)
	require.Contains(t, page, "Paul Mbarga, 42 minutes")
	require.Contains(t, page, event.Title)
	require.Less(t, strings.Index(page, teachings[1].Title), strings.Index(page, teachings[0].Title))

	// hidden or deleted between the writing and the sending
	runSQL(t, `UPDATE teachings SET published = false WHERE id = $1`, teachings[1].ID)
	runSQL(t, `DELETE FROM events WHERE id = $1`, event.ID)
	require.Equal(t, http.StatusOK, w.act(t, admin, draft.ID, "send").Code)
	w.turn(t)
	require.Len(t, w.brevo.campaigns, 1)
	sent := html.UnescapeString(w.brevo.campaigns[1].HTML)
	require.Equal(t, []string{reader.Email}, w.brevo.inList(w.brevo.campaigns[1].List))
	require.Contains(t, sent, teachings[0].Title)
	require.NotContains(t, sent, teachings[1].Title)
	require.NotContains(t, sent, event.Title)
	require.NotContains(t, sent, "À vivre ensemble")

	// back to a letter: what the news showed is forgotten
	write["event_ids"], write["teaching_ids"] = nil, []int64{teachings[0].ID}
	again := w.campaign(t, admin, write)
	response := send(t, w.router, http.MethodPut, admin.Token, fmt.Sprintf("/v1/admin/emails/campaigns/%d", again.ID), campaignText(nil))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	letter := decode[emailCampaignResponse](t, response)
	require.Equal(t, "letter", letter.Template)
	require.Empty(t, letter.TeachingIDs)
}

func TestOnlyTheAdminsWriteCampaigns(t *testing.T) {
	w := newEmailsWorld(t)
	m := w.member(t, true)
	for _, path := range []string{"overview", "audience", "campaigns", "preview?kind=welcome"} {
		require.Equal(t, http.StatusForbidden, send(t, w.router, http.MethodGet, m.Token, "/v1/admin/emails/"+path, nil).Code, path)
	}
	require.Equal(t, http.StatusForbidden, send(t, w.router, http.MethodPost, m.Token, "/v1/admin/emails/campaigns", campaignText(nil)).Code)
}

func TestTheAutomaticEmailsHaveAPreview(t *testing.T) {
	w := newEmailsWorld(t)
	admin := staffAdmin(t, w.router)
	for kind := range emailSamples(time.Now()) {
		response := send(t, w.router, http.MethodGet, admin.Token, "/v1/admin/emails/preview?language=en&kind="+kind, nil)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.NotEmpty(t, decode[emailPreviewResponse](t, response).Subject)
	}
	require.Equal(t, http.StatusNotFound, send(t, w.router, http.MethodGet, admin.Token, "/v1/admin/emails/preview?kind=other", nil).Code)
}

func TestACampaignReachesOnlyThoseWhoSaidYesADayAtATime(t *testing.T) {
	w := newEmailsWorld(t)
	w.server.config.Email.CampaignDaily = 2
	admin := staffAdmin(t, w.router)
	yes := []member{w.member(t, true), w.member(t, true), w.member(t, true)}
	no := w.member(t, false)
	// two accounts, one address: one email
	runSQL(t, `UPDATE profiles SET email = $1 WHERE user_id = $2`, yes[0].Email, yes[2].ID)
	extra := w.member(t, true)

	audience := decode[emailAudienceResponse](t, send(t, w.router, http.MethodGet, admin.Token, "/v1/admin/emails/audience", nil))
	require.Equal(t, 3, audience.Recipients)
	require.Equal(t, 2, audience.Days)

	draft := w.campaign(t, admin, nil)
	started := w.act(t, admin, draft.ID, "send")
	require.Equal(t, http.StatusOK, started.Code, started.Body.String())
	require.Equal(t, http.StatusConflict, w.act(t, admin, draft.ID, "send").Code)

	w.turn(t)
	w.turn(t)
	require.Len(t, w.brevo.campaigns, 1, "the rest waits for the next day")
	require.Len(t, w.brevo.inList(1), 2)
	require.Contains(t, w.brevo.campaigns[1].HTML, "{{ contact.CMFI_PRENOM }}")
	state := w.read(t, admin, draft.ID)
	require.Equal(t, []any{"sending", int32(3), int32(1), int32(2)}, []any{state.Status, state.Recipients, state.Pending, state.Sent})

	runSQL(t, `UPDATE email_campaign_batches SET sent_at = sent_at - interval '25 hours'`)
	w.turn(t)
	w.turn(t)
	require.Len(t, w.brevo.campaigns, 2)
	require.ElementsMatch(t, []string{yes[0].Email, yes[1].Email, extra.Email}, append(w.brevo.inList(1), w.brevo.inList(2)...))
	require.Empty(t, w.brevo.contacts[no.Email])
	require.Equal(t, "sent", w.read(t, admin, draft.ID).Status)

	w.worker.figuresAt = time.Time{}
	w.turn(t)
	figures := w.read(t, admin, draft.ID)
	require.Equal(t, []int32{3, 4, 2, 2}, []int32{figures.Sent, figures.Delivered, figures.Opened, figures.Clicked})
}

func TestAMemberWhoLeavesMeanwhileReceivesNothing(t *testing.T) {
	w := newEmailsWorld(t)
	admin := staffAdmin(t, w.router)
	stays, leaves := w.member(t, true), w.member(t, true)
	draft := w.campaign(t, admin, nil)
	require.Equal(t, http.StatusOK, w.act(t, admin, draft.ID, "send").Code)
	w.answerNews(t, leaves, false)
	w.turn(t)
	require.Equal(t, []string{stays.Email}, w.brevo.inList(1))
}

func TestACampaignNeedsRecipientsAndCanStop(t *testing.T) {
	w := newEmailsWorld(t)
	admin := staffAdmin(t, w.router)
	m := w.member(t, true)
	nobody := w.campaign(t, admin, map[string]any{"audience": map[string]string{"city": "Nowhere"}})
	refused := w.act(t, admin, nobody.ID, "send")
	require.Equal(t, http.StatusBadRequest, refused.Code)
	require.Equal(t, "NO_RECIPIENTS", errorCode(t, refused))

	draft := w.campaign(t, admin, nil)
	require.Equal(t, http.StatusConflict, w.act(t, admin, draft.ID, "cancel").Code)
	require.Equal(t, http.StatusOK, w.act(t, admin, draft.ID, "send").Code)
	require.Equal(t, http.StatusOK, w.act(t, admin, draft.ID, "cancel").Code)
	w.turn(t)
	require.Empty(t, w.brevo.campaigns)
	require.Empty(t, w.brevo.contacts[m.Email])
	require.Equal(t, "cancelled", w.read(t, admin, draft.ID).Status)
}

func TestACampaignBrevoDoesNotTakeWaitsAndLeavesOnce(t *testing.T) {
	w := newEmailsWorld(t)
	admin := staffAdmin(t, w.router)
	w.member(t, true)
	draft := w.campaign(t, admin, nil)
	require.Equal(t, http.StatusOK, w.act(t, admin, draft.ID, "send").Code)
	w.brevo.refuse = func(_, path string) (int, string) {
		if strings.HasSuffix(path, "/sendNow") {
			return 402, `{"code":"not_enough_credits","message":"no credits left"}`
		}
		return 0, ""
	}
	w.turn(t)
	w.turn(t)
	require.Contains(t, w.read(t, admin, draft.ID).Problem, "no credits left")
	require.Len(t, w.brevo.campaigns, 1)

	w.brevo.refuse = nil
	w.worker.campaignsAt = time.Time{}
	w.turn(t)
	require.Len(t, w.brevo.campaigns, 1, "the one prepared leaves")
	require.Equal(t, 1, w.brevo.campaigns[1].Sends)
	require.Empty(t, w.read(t, admin, draft.ID).Problem)

	// the server stopped before it knew: Brevo is asked, nothing leaves twice
	runSQL(t, `UPDATE email_campaign_batches SET status = 'preparing', sent_at = NULL`)
	w.turn(t)
	require.Equal(t, 1, w.brevo.campaigns[1].Sends)
	require.Equal(t, "sent", w.read(t, admin, draft.ID).Status)
}

func TestTheCampaignsLeaveRoomForTheAutomaticEmails(t *testing.T) {
	w := newEmailsWorld(t)
	w.server.config.Email.DailyLimit = 10
	admin := staffAdmin(t, w.router)
	for range 3 {
		w.member(t, true)
	}
	runSQL(t, `DELETE FROM emails`)
	draft := w.campaign(t, admin, nil)
	require.Equal(t, http.StatusOK, w.act(t, admin, draft.ID, "send").Code)
	runSQL(t, `INSERT INTO emails (user_id, kind, dedupe_key, status, sent_at) SELECT $1, 'welcome', 'room:' || n, 'sent', now() FROM generate_series(1, 8) n`, admin.ID)
	w.turn(t)
	require.Empty(t, w.brevo.campaigns, "2 places for 3 members: later, all together")
	runSQL(t, `DELETE FROM emails`)
	w.turn(t)
	require.Len(t, w.brevo.campaigns, 1)
}

func TestTheOverviewOfTheEmails(t *testing.T) {
	w := newEmailsWorld(t)
	admin := staffAdmin(t, w.router)
	runSQL(t, `DELETE FROM emails`)
	registerMember(t, w.router, map[string]string{"email": address()})
	w.turn(t)
	overview := decode[struct {
		Enabled bool `json:"enabled"`
		Reach   struct {
			WithAddress int `json:"with_address"`
		} `json:"reach"`
		Day struct {
			Limit, Automatic int
		} `json:"day"`
		Automatic []struct {
			Kind string `json:"kind"`
			Sent int    `json:"sent"`
		} `json:"automatic"`
	}](t, send(t, w.router, http.MethodGet, admin.Token, "/v1/admin/emails/overview", nil))
	require.True(t, overview.Enabled)
	require.Positive(t, overview.Reach.WithAddress)
	require.Equal(t, 300, overview.Day.Limit)
	require.Equal(t, 1, overview.Day.Automatic)
	require.Equal(t, mails.Welcome, overview.Automatic[0].Kind)
}

func TestTheKeyOfAnEmailOutlivesItsTries(t *testing.T) {
	require.Less(t, brevo.KeyLifetime, 30*time.Minute)
}
