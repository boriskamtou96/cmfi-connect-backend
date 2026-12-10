package api

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// signFinances signs the commitments of [m] in [currency], with the starter
// envelopes given.
func signFinances(t *testing.T, router http.Handler, m member, currency string, envelopes ...string) financeProfileResponse {
	t.Helper()
	response := send(t, router, http.MethodPut, m.Token, "/v1/finances/profile", map[string]any{
		"currency": currency, "budget_commitment": true, "tithe_commitment": true, "offering_commitment": true,
		"savings_percent": 10, "starter_envelopes": envelopes,
	})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[financeProfileResponse](t, response)
}

// addEntry notes money for [m]; it must be accepted.
func addEntry(t *testing.T, router http.Handler, m member, body map[string]any) financeEntryResponse {
	t.Helper()
	response := send(t, router, http.MethodPost, m.Token, "/v1/finances/entries", body)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	return decode[financeEntryResponse](t, response)
}

func envelopeNamed(t *testing.T, envelopes []envelopeMonth, name string) envelopeMonth {
	t.Helper()
	for _, envelope := range envelopes {
		if envelope.Name == name {
			return envelope
		}
	}
	t.Fatalf("no envelope %q in %v", name, envelopes)
	return envelopeMonth{}
}

func financeMonth(t *testing.T, router http.Handler, m member, month string) financeMonthResponse {
	t.Helper()
	response := send(t, router, http.MethodGet, m.Token, "/v1/finances/months/"+month, nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[financeMonthResponse](t, response)
}

func TestFinanceProfileIsSignedOnce(t *testing.T) {
	router := newTestRouter(t)
	grace := registerMember(t, router, nil)

	missing := send(t, router, http.MethodGet, grace.Token, "/v1/finances/profile", nil)
	require.Equal(t, http.StatusNotFound, missing.Code)

	starters := []string{"Logement", "Nourriture", "Transport", "Santé", "Famille", "Éducation", "Autres"}
	profile := signFinances(t, router, grace, "XAF", starters...)
	require.Equal(t, "XAF", profile.Currency)
	require.True(t, profile.TitheCommitment)
	require.Equal(t, int32(10), *profile.SavingsPercent)
	require.Equal(t, []bool{false, false, false, false, false, false}, profile.DebtSteps)

	read := decode[financeProfileResponse](t, send(t, router, http.MethodGet, grace.Token, "/v1/finances/profile", nil))
	require.Equal(t, profile.CommittedAt, read.CommittedAt)

	envelopes := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, grace.Token, "/v1/finances/envelopes", nil))
	require.Len(t, envelopes, 7)
	require.Equal(t, "Logement", envelopes[0].Name)

	// signed again: the envelopes she has stay as they are
	again := signFinances(t, router, grace, "XAF", "Autre chose")
	require.Equal(t, profile.CommittedAt, again.CommittedAt)
	require.Len(t, decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, grace.Token, "/v1/finances/envelopes", nil)), 7)
}

func TestFinanceCurrencyIsLockedOnceUsed(t *testing.T) {
	router := newTestRouter(t)
	paul := registerMember(t, router, nil)
	signFinances(t, router, paul, "XAF")

	// nothing noted yet: free to change
	require.Equal(t, "USD", signFinances(t, router, paul, "USD").Currency)

	addEntry(t, router, paul, map[string]any{"kind": "income", "amount": 150000, "day": "2026-12-01"})
	locked := send(t, router, http.MethodPut, paul.Token, "/v1/finances/profile", map[string]any{"currency": "EUR"})
	require.Equal(t, http.StatusConflict, locked.Code, locked.Body.String())
	require.Equal(t, "CURRENCY_LOCKED", errorCode(t, locked))

	// the same currency: the rest still changes
	kept := send(t, router, http.MethodPut, paul.Token, "/v1/finances/profile", map[string]any{"currency": "USD", "in_debt": true})
	require.Equal(t, http.StatusOK, kept.Code, kept.Body.String())
	require.True(t, decode[financeProfileResponse](t, kept).InDebt)
}

func TestFinanceProfileIsChecked(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	for _, body := range []map[string]any{
		{"currency": "BTC"},
		{"currency": "XAF", "savings_percent": 101},
		{"currency": "XAF", "debt_steps": []bool{true, true, false, false, false}},
		{"currency": "XAF", "savings_start": -1},
		{"currency": "XAF", "starter_envelopes": []string{strings.Repeat("a", 41)}},
	} {
		response := send(t, router, http.MethodPut, m.Token, "/v1/finances/profile", body)
		require.Equal(t, http.StatusBadRequest, response.Code, "%v: %s", body, response.Body.String())
	}
}

func TestAFinanceMonthAddsUp(t *testing.T) {
	router := newTestRouter(t)
	grace := registerMember(t, router, nil)
	signFinances(t, router, grace, "XAF", "Logement", "Nourriture")
	envelopes := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, grace.Token, "/v1/finances/envelopes", nil))
	food := envelopes[1].ID

	planned := send(t, router, http.MethodPut, grace.Token, fmt.Sprintf("/v1/finances/months/2026-12/envelopes/%d", food), map[string]any{"planned": 25000})
	require.Equal(t, http.StatusNoContent, planned.Code, planned.Body.String())

	addEntry(t, router, grace, map[string]any{"kind": "income", "amount": 100000, "day": "2026-12-01"})
	addEntry(t, router, grace, map[string]any{"kind": "tithe", "amount": 10000, "day": "2026-12-02"})
	addEntry(t, router, grace, map[string]any{"kind": "offering", "amount": 2000, "day": "2026-12-02"})
	addEntry(t, router, grace, map[string]any{"kind": "expense", "amount": 29000, "day": "2026-12-10", "envelope_id": food, "note": "  Marché  "})
	addEntry(t, router, grace, map[string]any{"kind": "expense", "amount": 1000, "day": "2026-12-31", "envelope_id": food})
	addEntry(t, router, grace, map[string]any{"kind": "expense", "amount": 7000, "day": "2027-01-01", "envelope_id": food})
	addEntry(t, router, grace, map[string]any{"kind": "saving", "amount": 5000, "day": "2026-12-20"})

	december := financeMonth(t, router, grace, "2026-12")
	require.Equal(t, "2026-12", december.Month)
	require.Equal(t, "XAF", december.Currency)
	require.Equal(t, 12.0, *december.Report.GivenPercent)
	require.True(t, *december.Report.TitheFaithful)
	require.Equal(t, int64(0), december.Report.TitheDue)
	require.False(t, *december.Report.BudgetKept)
	require.Equal(t, int64(5000), december.Report.Saved)
	nourriture := envelopeNamed(t, december.Envelopes, "Nourriture")
	require.Equal(t, int64(25000), nourriture.Planned)
	require.Equal(t, int64(30000), nourriture.Spent)
	require.Len(t, december.Entries, 6)
	require.Equal(t, "2026-12-31", december.Entries[0].Day, "the newest first")
	require.Equal(t, "Marché", december.Entries[2].Note)

	// the expense of the 1st of January is January's
	require.Equal(t, int64(7000), envelopeNamed(t, financeMonth(t, router, grace, "2027-01").Envelopes, "Nourriture").Spent)
}

func TestBudgetsAreCopiedFromTheLastMonth(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF", "Logement")
	envelope := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, m.Token, "/v1/finances/envelopes", nil))[0].ID
	budget := func(month string, planned int) {
		response := send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/months/%s/envelopes/%d", month, envelope), map[string]any{"planned": planned})
		require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	}
	budget("2026-12", 50000)

	// January opened: December's budget
	require.Equal(t, int64(50000), financeMonth(t, router, m, "2027-01").Envelopes[0].Planned)

	// January changed: December stays
	budget("2027-01", 60000)
	require.Equal(t, int64(50000), financeMonth(t, router, m, "2026-12").Envelopes[0].Planned)
	require.Equal(t, int64(60000), financeMonth(t, router, m, "2027-02").Envelopes[0].Planned)

	// a month before any budget has none
	require.Equal(t, int64(0), financeMonth(t, router, m, "2026-10").Envelopes[0].Planned)
}

func TestAnArchivedEnvelopeKeepsItsPast(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF", "Logement", "Nourriture")
	envelopes := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, m.Token, "/v1/finances/envelopes", nil))
	housing, food := envelopes[0].ID, envelopes[1].ID
	send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/months/2026-12/envelopes/%d", food), map[string]any{"planned": 25000})
	addEntry(t, router, m, map[string]any{"kind": "expense", "amount": 3000, "day": "2026-12-05", "envelope_id": food})

	// unused: deleted; used: archived
	require.Equal(t, http.StatusNoContent, send(t, router, http.MethodDelete, m.Token, fmt.Sprintf("/v1/finances/envelopes/%d", housing), nil).Code)
	require.Equal(t, http.StatusNoContent, send(t, router, http.MethodDelete, m.Token, fmt.Sprintf("/v1/finances/envelopes/%d", food), nil).Code)
	require.Empty(t, decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, m.Token, "/v1/finances/envelopes", nil)))

	december := financeMonth(t, router, m, "2026-12")
	require.Len(t, december.Envelopes, 1)
	require.True(t, december.Envelopes[0].Archived)
	require.Equal(t, int64(3000), december.Envelopes[0].Spent)
	require.Empty(t, financeMonth(t, router, m, "2027-02").Envelopes)

	// no new expense in an archived envelope
	refused := send(t, router, http.MethodPost, m.Token, "/v1/finances/entries", map[string]any{"kind": "expense", "amount": 100, "day": "2027-02-01", "envelope_id": food})
	require.Equal(t, http.StatusBadRequest, refused.Code, refused.Body.String())
}

func TestFinancesAreTheMembersOwn(t *testing.T) {
	router := newTestRouter(t)
	grace := registerMember(t, router, nil)
	other := registerMember(t, router, nil)
	signFinances(t, router, grace, "XAF", "Logement")
	signFinances(t, router, other, "XAF")
	envelope := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, grace.Token, "/v1/finances/envelopes", nil))[0].ID
	entry := addEntry(t, router, grace, map[string]any{"kind": "income", "amount": 100000, "day": "2026-12-01"})

	for _, call := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, fmt.Sprintf("/v1/finances/entries/%d", entry.ID), map[string]any{"kind": "income", "amount": 1, "day": "2026-12-01"}},
		{http.MethodDelete, fmt.Sprintf("/v1/finances/entries/%d", entry.ID), nil},
		{http.MethodPut, fmt.Sprintf("/v1/finances/envelopes/%d", envelope), map[string]any{"name": "À moi", "position": 0}},
		{http.MethodDelete, fmt.Sprintf("/v1/finances/envelopes/%d", envelope), nil},
		{http.MethodPut, fmt.Sprintf("/v1/finances/months/2026-12/envelopes/%d", envelope), map[string]any{"planned": 1}},
	} {
		response := send(t, router, call.method, other.Token, call.path, call.body)
		require.Equal(t, http.StatusNotFound, response.Code, "%s %s: %s", call.method, call.path, response.Body.String())
	}
	// an expense in someone else's envelope
	refused := send(t, router, http.MethodPost, other.Token, "/v1/finances/entries", map[string]any{"kind": "expense", "amount": 100, "day": "2026-12-01", "envelope_id": envelope})
	require.Equal(t, http.StatusBadRequest, refused.Code)

	require.Empty(t, financeMonth(t, router, other, "2026-12").Entries)
	require.Empty(t, decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, other.Token, "/v1/finances/envelopes", nil)))
	mine := financeMonth(t, router, grace, "2026-12")
	require.Len(t, mine.Entries, 1)
	require.Equal(t, int64(100000), mine.Entries[0].Amount)
	require.Len(t, mine.Envelopes, 1)
}

func TestAFinanceEntryIsChecked(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)

	// nothing without the commitments
	early := send(t, router, http.MethodPost, m.Token, "/v1/finances/entries", map[string]any{"kind": "income", "amount": 1, "day": "2026-12-01"})
	require.Equal(t, http.StatusConflict, early.Code, early.Body.String())
	require.Equal(t, "NO_FINANCE_PROFILE", errorCode(t, early))

	signFinances(t, router, m, "XAF", "Logement")
	envelope := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, m.Token, "/v1/finances/envelopes", nil))[0].ID
	for _, body := range []map[string]any{
		{"kind": "income", "amount": 0, "day": "2026-12-01"},
		{"kind": "income", "amount": 1_000_000_000_001, "day": "2026-12-01"},
		{"kind": "gift", "amount": 10, "day": "2026-12-01"},
		{"kind": "expense", "amount": 10, "day": "2026-12-01"},
		{"kind": "income", "amount": 10, "day": "2026-12-01", "envelope_id": envelope},
		{"kind": "income", "amount": 10, "day": "31/12/2026"},
		{"kind": "income", "amount": 10, "day": "2026-12-01", "note": strings.Repeat("é", 121)},
	} {
		response := send(t, router, http.MethodPost, m.Token, "/v1/finances/entries", body)
		require.Equal(t, http.StatusBadRequest, response.Code, "%v: %s", body, response.Body.String())
	}
	require.Equal(t, http.StatusBadRequest, send(t, router, http.MethodGet, m.Token, "/v1/finances/months/2026-13", nil).Code)

	// changed, then deleted
	entry := addEntry(t, router, m, map[string]any{"kind": "income", "amount": 10, "day": "2026-12-01"})
	changed := send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/entries/%d", entry.ID), map[string]any{"kind": "tithe", "amount": 20, "day": "2026-12-03"})
	require.Equal(t, http.StatusOK, changed.Code, changed.Body.String())
	require.Equal(t, "tithe", decode[financeEntryResponse](t, changed).Kind)
	require.Equal(t, http.StatusNoContent, send(t, router, http.MethodDelete, m.Token, fmt.Sprintf("/v1/finances/entries/%d", entry.ID), nil).Code)
	require.Equal(t, http.StatusNotFound, send(t, router, http.MethodDelete, m.Token, fmt.Sprintf("/v1/finances/entries/%d", entry.ID), nil).Code)
}

func listDebts(t *testing.T, router http.Handler, m member) []debtResponse {
	t.Helper()
	response := send(t, router, http.MethodGet, m.Token, "/v1/finances/debts", nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[[]debtResponse](t, response)
}

func addDebt(t *testing.T, router http.Handler, m member, creditor string, amount int) debtResponse {
	t.Helper()
	response := send(t, router, http.MethodPost, m.Token, "/v1/finances/debts", map[string]any{"creditor": creditor, "amount": amount, "started_on": "2026-06-01"})
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	return decode[debtResponse](t, response)
}

func TestDebtsAreRepaidOneAfterTheOther(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	bank := addDebt(t, router, m, "Banque", 50000)
	uncle := addDebt(t, router, m, "Tonton Jean", 20000)

	debts := listDebts(t, router, m)
	require.Equal(t, []int64{uncle.ID, bank.ID}, []int64{debts[0].ID, debts[1].ID}, "the smallest first")

	paid := send(t, router, http.MethodPost, m.Token, fmt.Sprintf("/v1/finances/debts/%d/payments", uncle.ID), map[string]any{"amount": 20000, "paid_on": "2026-12-15"})
	require.Equal(t, http.StatusCreated, paid.Code, paid.Body.String())
	settled := decode[debtResponse](t, paid)
	require.True(t, settled.Closed)
	require.Equal(t, int64(0), settled.Left)
	require.Len(t, settled.Payments, 1)

	debts = listDebts(t, router, m)
	require.Equal(t, bank.ID, debts[0].ID, "the settled ones last")
	require.False(t, debts[0].Closed)

	december := financeMonth(t, router, m, "2026-12")
	require.Equal(t, int64(20000), december.Report.DebtsRepaid)
	require.True(t, december.Report.DebtsGoingDown)
	require.Equal(t, int64(50000), december.Report.DebtsLeft)
	require.Equal(t, int64(1), december.Report.DebtsClosed)
	require.True(t, december.Report.InDebt)

	// November: nothing repaid yet, both open
	november := financeMonth(t, router, m, "2026-11")
	require.Equal(t, int64(70000), november.Report.DebtsLeft)
	require.False(t, november.Report.DebtsGoingDown)
}

func TestADebtPaymentCannotExceedWhatIsLeft(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	debt := addDebt(t, router, m, "Boutique", 10000)
	send(t, router, http.MethodPost, m.Token, fmt.Sprintf("/v1/finances/debts/%d/payments", debt.ID), map[string]any{"amount": 6000, "paid_on": "2026-12-01"})

	tooMuch := send(t, router, http.MethodPost, m.Token, fmt.Sprintf("/v1/finances/debts/%d/payments", debt.ID), map[string]any{"amount": 4001, "paid_on": "2026-12-02"})
	require.Equal(t, http.StatusBadRequest, tooMuch.Code, tooMuch.Body.String())
	require.Equal(t, "PAYMENT_TOO_LARGE", errorCode(t, tooMuch))

	// the debt can't go under what was repaid either
	lower := send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/debts/%d", debt.ID), map[string]any{"creditor": "Boutique", "amount": 5000, "started_on": "2026-06-01"})
	require.Equal(t, http.StatusBadRequest, lower.Code, lower.Body.String())
}

func TestDeletingAPaymentReopensTheDebt(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	debt := addDebt(t, router, m, "Boutique", 10000)
	paid := decode[debtResponse](t, send(t, router, http.MethodPost, m.Token, fmt.Sprintf("/v1/finances/debts/%d/payments", debt.ID), map[string]any{"amount": 10000, "paid_on": "2026-12-01"}))
	require.True(t, paid.Closed)

	gone := send(t, router, http.MethodDelete, m.Token, fmt.Sprintf("/v1/finances/debts/%d/payments/%d", debt.ID, paid.Payments[0].ID), nil)
	require.Equal(t, http.StatusNoContent, gone.Code, gone.Body.String())
	reopened := listDebts(t, router, m)[0]
	require.False(t, reopened.Closed)
	require.Equal(t, int64(10000), reopened.Left)
}

func TestDebtsAreTheMembersOwn(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	other := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	signFinances(t, router, other, "XAF")
	debt := addDebt(t, router, m, "Banque", 10000)
	paid := decode[debtResponse](t, send(t, router, http.MethodPost, m.Token, fmt.Sprintf("/v1/finances/debts/%d/payments", debt.ID), map[string]any{"amount": 1000, "paid_on": "2026-12-01"}))

	for _, call := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, fmt.Sprintf("/v1/finances/debts/%d", debt.ID), map[string]any{"creditor": "x", "amount": 1, "started_on": "2026-06-01"}},
		{http.MethodDelete, fmt.Sprintf("/v1/finances/debts/%d", debt.ID), nil},
		{http.MethodPost, fmt.Sprintf("/v1/finances/debts/%d/payments", debt.ID), map[string]any{"amount": 1, "paid_on": "2026-12-01"}},
		{http.MethodDelete, fmt.Sprintf("/v1/finances/debts/%d/payments/%d", debt.ID, paid.Payments[0].ID), nil},
	} {
		response := send(t, router, call.method, other.Token, call.path, call.body)
		require.Equal(t, http.StatusNotFound, response.Code, "%s %s: %s", call.method, call.path, response.Body.String())
	}
	require.Empty(t, listDebts(t, router, other))
	require.Equal(t, int64(1000), listDebts(t, router, m)[0].Paid)
}

func TestTwoPaymentsAtOnceCannotOverpayADebt(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	debt := addDebt(t, router, m, "Boutique", 10000)

	// the whole debt repaid ten times at once (a double tap, a retry): once only
	codes := make(chan int, 10)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- send(t, router, http.MethodPost, m.Token, fmt.Sprintf("/v1/finances/debts/%d/payments", debt.ID), map[string]any{"amount": 10000, "paid_on": "2026-12-01"}).Code
		}()
	}
	wg.Wait()
	close(codes)
	created := 0
	for code := range codes {
		if code == http.StatusCreated {
			created++
		}
	}
	require.Equal(t, 1, created)
	require.Equal(t, int64(10000), listDebts(t, router, m)[0].Paid)
}

func TestAnExpenseOfAnArchivedEnvelopeCanBeCorrected(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF", "Logement", "Nourriture")
	envelopes := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, m.Token, "/v1/finances/envelopes", nil))
	housing, food := envelopes[0].ID, envelopes[1].ID
	market := addEntry(t, router, m, map[string]any{"kind": "expense", "amount": 3000, "day": "2026-12-05", "envelope_id": food})
	rent := addEntry(t, router, m, map[string]any{"kind": "expense", "amount": 40000, "day": "2026-12-01", "envelope_id": housing})
	require.Equal(t, http.StatusNoContent, send(t, router, http.MethodDelete, m.Token, fmt.Sprintf("/v1/finances/envelopes/%d", food), nil).Code)

	// its own expense stays correctable
	fixed := send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/entries/%d", market.ID), map[string]any{"kind": "expense", "amount": 3500, "day": "2026-12-05", "envelope_id": food, "note": "Marché"})
	require.Equal(t, http.StatusOK, fixed.Code, fixed.Body.String())
	require.Equal(t, int64(3500), decode[financeEntryResponse](t, fixed).Amount)

	// another expense can't move into it
	moved := send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/entries/%d", rent.ID), map[string]any{"kind": "expense", "amount": 40000, "day": "2026-12-01", "envelope_id": food})
	require.Equal(t, http.StatusBadRequest, moved.Code, moved.Body.String())
}

func TestReadingAMonthForOthersWritesNoBudget(t *testing.T) {
	router := newTestRouter(t)
	admin := staffAdmin(t, router)
	grace := registerMember(t, router, nil)
	paul := registerMember(t, router, nil)
	signFinances(t, router, grace, "XAF", "Logement")
	link := chooseAuthority(t, router, grace, paul, false)
	shareFinances(t, router, grace, link.ID, true)
	envelope := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, grace.Token, "/v1/finances/envelopes", nil))[0].ID
	budget := func(month string, planned int) {
		response := send(t, router, http.MethodPut, grace.Token, fmt.Sprintf("/v1/finances/months/%s/envelopes/%d", month, envelope), map[string]any{"planned": planned})
		require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	}
	budget("2026-12", 50000)

	// March read by the admins and the authority before Grace opens it
	require.Equal(t, http.StatusOK, send(t, router, http.MethodGet, admin.Token, "/v1/admin/finances/stats?month=2027-03", nil).Code)
	require.Equal(t, http.StatusOK, send(t, router, http.MethodGet, paul.Token, fmt.Sprintf("/v1/disciples/%d/finances?month=2027-04", link.ID), nil).Code)

	// January's budget still reaches March and April
	budget("2027-01", 60000)
	require.Equal(t, int64(60000), financeMonth(t, router, grace, "2027-03").Envelopes[0].Planned)
	require.Equal(t, int64(60000), financeMonth(t, router, grace, "2027-04").Envelopes[0].Planned)
}

// The app sends its offline queue again when an answer was lost: a creation
// with the same client_id gives back what was made the first time.
func TestACreationSentAgainIsMadeOnce(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")

	entryID := uuid.New()
	entry := map[string]any{"kind": "income", "amount": 150000, "day": "2026-12-10", "client_id": entryID}
	first := addEntry(t, router, m, entry)
	again := addEntry(t, router, m, entry)
	require.Equal(t, first.ID, again.ID)
	// without a client_id, the same money twice is two entries
	other := addEntry(t, router, m, map[string]any{"kind": "income", "amount": 150000, "day": "2026-12-10"})
	require.NotEqual(t, first.ID, other.ID)
	require.Len(t, financeMonth(t, router, m, "2026-12").Entries, 2)

	envelope := map[string]any{"name": "Loyer", "client_id": uuid.New()}
	madeEnvelope := send(t, router, http.MethodPost, m.Token, "/v1/finances/envelopes", envelope)
	require.Equal(t, http.StatusCreated, madeEnvelope.Code, madeEnvelope.Body.String())
	envelopeAgain := send(t, router, http.MethodPost, m.Token, "/v1/finances/envelopes", envelope)
	require.Equal(t, http.StatusCreated, envelopeAgain.Code, envelopeAgain.Body.String())
	require.Equal(t, decode[financeEnvelopeResponse](t, madeEnvelope).ID, decode[financeEnvelopeResponse](t, envelopeAgain).ID)

	debt := map[string]any{"creditor": "Boutique", "amount": 10000, "started_on": "2026-06-01", "client_id": uuid.New()}
	madeDebt := send(t, router, http.MethodPost, m.Token, "/v1/finances/debts", debt)
	require.Equal(t, http.StatusCreated, madeDebt.Code, madeDebt.Body.String())
	debtID := decode[debtResponse](t, madeDebt).ID
	payment := map[string]any{"amount": 10000, "paid_on": "2026-12-01", "client_id": uuid.New()}
	paymentPath := fmt.Sprintf("/v1/finances/debts/%d/payments", debtID)
	paid := send(t, router, http.MethodPost, m.Token, paymentPath, payment)
	require.Equal(t, http.StatusCreated, paid.Code, paid.Body.String())
	// the whole debt is repaid: sent again, it is not "too large"
	paidAgain := send(t, router, http.MethodPost, m.Token, paymentPath, payment)
	require.Equal(t, http.StatusCreated, paidAgain.Code, paidAgain.Body.String())
	require.Len(t, decode[debtResponse](t, paidAgain).Payments, 1)
	debtAgain := send(t, router, http.MethodPost, m.Token, "/v1/finances/debts", debt)
	require.Equal(t, http.StatusCreated, debtAgain.Code, debtAgain.Body.String())
	require.Equal(t, debtID, decode[debtResponse](t, debtAgain).ID)
	require.True(t, decode[debtResponse](t, debtAgain).Closed, "read whole, with its repayment")
	require.Len(t, listDebts(t, router, m), 1)

	// another member's id is theirs: the same client_id makes a new entry
	n := registerMember(t, router, nil)
	signFinances(t, router, n, "XAF")
	require.NotEqual(t, first.ID, addEntry(t, router, n, entry).ID)
}

// Two sends of the same creation at once still make one row.
func TestTheSameCreationTwiceAtOnceIsMadeOnce(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	entry := map[string]any{"kind": "income", "amount": 5000, "day": "2026-12-10", "client_id": uuid.New()}

	var wg sync.WaitGroup
	ids := make([]int64, 4)
	for i := range ids {
		wg.Go(func() { ids[i] = addEntry(t, router, m, entry).ID })
	}
	wg.Wait()
	for _, id := range ids {
		require.Equal(t, ids[0], id)
	}
	require.Len(t, financeMonth(t, router, m, "2026-12").Entries, 1)
}
