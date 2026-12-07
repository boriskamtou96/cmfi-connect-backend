package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// onFinanceDay makes [day] ("2027-01-15") today for Mes finances, until the
// test ends.
func onFinanceDay(t *testing.T, day string) {
	t.Helper()
	at, err := time.Parse(time.DateOnly, day)
	require.NoError(t, err)
	previous := financeNow
	financeNow = func() time.Time { return at }
	t.Cleanup(func() { financeNow = previous })
}

// addEnvelope creates an envelope for [m]; it must be accepted.
func addEnvelope(t *testing.T, router http.Handler, m member, body map[string]any) financeEnvelopeResponse {
	t.Helper()
	response := send(t, router, http.MethodPost, m.Token, "/v1/finances/envelopes", body)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	return decode[financeEnvelopeResponse](t, response)
}

// changeEnvelope replaces an envelope of [m]; it must be accepted.
func changeEnvelope(t *testing.T, router http.Handler, m member, id int64, body map[string]any) financeEnvelopeResponse {
	t.Helper()
	response := send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/envelopes/%d", id), body)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[financeEnvelopeResponse](t, response)
}

// planIn types what is planned in an envelope for a month (nil: back to what
// its share gives).
func planIn(t *testing.T, router http.Handler, m member, month string, id int64, planned any) {
	t.Helper()
	response := send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/months/%s/envelopes/%d", month, id), map[string]any{"planned": planned})
	require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
}

func plannedIn(t *testing.T, router http.Handler, m member, month, name string) int64 {
	t.Helper()
	return envelopeNamed(t, financeMonth(t, router, m, month).Envelopes, name).Planned
}

func TestAShareFillsThePlanFromTheIncome(t *testing.T) {
	onFinanceDay(t, "2026-12-07")
	router := newTestRouter(t)
	grace := registerMember(t, router, nil)
	signFinances(t, router, grace, "XAF")
	house := addEnvelope(t, router, grace, map[string]any{"name": "Maison", "category": "housing", "share_percent": 20})
	require.Equal(t, "housing", *house.Category)
	require.Equal(t, int32(20), *house.SharePercent)
	require.Nil(t, house.ShareAmount)
	food := addEnvelope(t, router, grace, map[string]any{"name": "Nourriture", "category": "food", "share_amount": 40000})
	require.Equal(t, int64(40000), *food.ShareAmount)
	addEnvelope(t, router, grace, map[string]any{"name": "Divers"})

	// no income yet: a percent plans nothing, a fixed amount is planned
	december := financeMonth(t, router, grace, "2026-12")
	require.Equal(t, int64(0), envelopeNamed(t, december.Envelopes, "Maison").Planned)
	require.Equal(t, int64(40000), envelopeNamed(t, december.Envelopes, "Nourriture").Planned)
	require.Equal(t, int64(0), envelopeNamed(t, december.Envelopes, "Divers").Planned)

	addEntry(t, router, grace, map[string]any{"kind": "income", "amount": 152500, "day": "2026-12-05"})
	december = financeMonth(t, router, grace, "2026-12")
	maison := envelopeNamed(t, december.Envelopes, "Maison")
	require.Equal(t, int64(30500), maison.Planned)
	require.Equal(t, "housing", *maison.Category)
	require.Equal(t, int32(20), *maison.SharePercent)
	require.False(t, maison.Adjusted)
	nourriture := envelopeNamed(t, december.Envelopes, "Nourriture")
	require.Equal(t, int64(40000), nourriture.Planned)
	require.Equal(t, int64(40000), *nourriture.ShareAmount)
	require.Nil(t, envelopeNamed(t, december.Envelopes, "Divers").Category)

	// a second income of the month counts too, rounded to the nearest
	addEntry(t, router, grace, map[string]any{"kind": "income", "amount": 13, "day": "2026-12-20"})
	require.Equal(t, int64(30503), plannedIn(t, router, grace, "2026-12", "Maison"), "20 % of 152 513 is 30 502,6")

	// the next month follows its own incomes, with nothing copied
	require.Equal(t, int64(0), plannedIn(t, router, grace, "2027-01", "Maison"))
	require.Equal(t, int64(40000), plannedIn(t, router, grace, "2027-01", "Nourriture"))

	// the balance reads the same plan
	addEntry(t, router, grace, map[string]any{"kind": "expense", "amount": 31000, "day": "2026-12-21", "envelope_id": house.ID})
	require.False(t, *financeMonth(t, router, grace, "2026-12").Report.BudgetKept)
}

func TestATypedAmountWinsForItsMonthOnly(t *testing.T) {
	onFinanceDay(t, "2026-12-07")
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	house := addEnvelope(t, router, m, map[string]any{"name": "Maison", "share_percent": 20})
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 100000, "day": "2026-12-01"})
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 100000, "day": "2027-01-01"})

	planIn(t, router, m, "2026-12", house.ID, 25000)
	december := envelopeNamed(t, financeMonth(t, router, m, "2026-12").Envelopes, "Maison")
	require.Equal(t, int64(25000), december.Planned)
	require.True(t, december.Adjusted)

	// an envelope with a share is not copied to the next month
	january := envelopeNamed(t, financeMonth(t, router, m, "2027-01").Envelopes, "Maison")
	require.Equal(t, int64(20000), january.Planned)
	require.False(t, january.Adjusted)

	// back to what the share gives
	planIn(t, router, m, "2026-12", house.ID, nil)
	december = envelopeNamed(t, financeMonth(t, router, m, "2026-12").Envelopes, "Maison")
	require.Equal(t, int64(20000), december.Planned)
	require.False(t, december.Adjusted)
}

func TestAnEnvelopeByHandNeedsAnAmount(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF", "Logement")
	envelope := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, m.Token, "/v1/finances/envelopes", nil))[0].ID

	refused := send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/months/2026-12/envelopes/%d", envelope), map[string]any{"planned": nil})
	require.Equal(t, http.StatusBadRequest, refused.Code, refused.Body.String())
}

func TestChangingAShareLeavesThePast(t *testing.T) {
	onFinanceDay(t, "2026-12-07")
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	house := addEnvelope(t, router, m, map[string]any{"name": "Maison", "share_percent": 20})
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 100000, "day": "2026-12-01"})
	require.Equal(t, int64(20000), plannedIn(t, router, m, "2026-12", "Maison"))

	// in January a correction is typed, then the share changes
	onFinanceDay(t, "2027-01-10")
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 200000, "day": "2027-01-02"})
	planIn(t, router, m, "2027-01", house.ID, 45000)
	changed := changeEnvelope(t, router, m, house.ID, map[string]any{"name": "Maison", "position": house.Position, "share_percent": 30})
	require.Equal(t, int32(30), *changed.SharePercent)

	// January follows the new share (the typed amount is gone), December keeps
	// its amount, even when one of its incomes is noted late
	require.Equal(t, int64(60000), plannedIn(t, router, m, "2027-01", "Maison"))
	require.Equal(t, int64(20000), plannedIn(t, router, m, "2026-12", "Maison"))
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 50000, "day": "2026-12-28"})
	require.Equal(t, int64(20000), plannedIn(t, router, m, "2026-12", "Maison"))

	// a new name alone moves nothing
	planIn(t, router, m, "2027-01", house.ID, 61000)
	changeEnvelope(t, router, m, house.ID, map[string]any{"name": "Loyer", "position": house.Position, "share_percent": 30})
	require.Equal(t, int64(61000), plannedIn(t, router, m, "2027-01", "Loyer"))
}

func TestAnEnvelopeByHandTakesAShare(t *testing.T) {
	onFinanceDay(t, "2026-10-03")
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF", "Logement", "Nourriture")
	envelopes := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, m.Token, "/v1/finances/envelopes", nil))
	housing, food := envelopes[0], envelopes[1]
	planIn(t, router, m, "2026-10", housing.ID, 50000)
	planIn(t, router, m, "2026-10", food.ID, 30000)
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 100000, "day": "2026-11-01"})
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 100000, "day": "2026-12-01"})

	// December: November was never opened; the housing takes a share
	onFinanceDay(t, "2026-12-07")
	changeEnvelope(t, router, m, housing.ID, map[string]any{"name": "Logement", "position": housing.Position, "category": "housing", "share_percent": 25})

	// November keeps October's amount, as opening it would have shown
	require.Equal(t, int64(50000), plannedIn(t, router, m, "2026-11", "Logement"))
	require.Equal(t, int64(25000), plannedIn(t, router, m, "2026-12", "Logement"))
	// the envelope still by hand is copied month after month
	require.Equal(t, int64(30000), plannedIn(t, router, m, "2026-11", "Nourriture"))
	require.Equal(t, int64(30000), plannedIn(t, router, m, "2026-12", "Nourriture"))
	require.Equal(t, int64(30000), plannedIn(t, router, m, "2027-01", "Nourriture"))
}

func TestRemovingAShareKeepsTheMonthsAmount(t *testing.T) {
	onFinanceDay(t, "2026-12-07")
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	house := addEnvelope(t, router, m, map[string]any{"name": "Maison", "share_percent": 20})
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 100000, "day": "2026-12-01"})

	byHand := changeEnvelope(t, router, m, house.ID, map[string]any{"name": "Maison", "position": house.Position})
	require.Nil(t, byHand.SharePercent)
	require.Nil(t, byHand.ShareAmount)

	// December keeps what it showed, and January copies it like any envelope by hand
	december := envelopeNamed(t, financeMonth(t, router, m, "2026-12").Envelopes, "Maison")
	require.Equal(t, int64(20000), december.Planned)
	require.False(t, december.Adjusted)
	require.Equal(t, int64(20000), plannedIn(t, router, m, "2027-01", "Maison"))
}

func TestANewEnvelopeWithAShareLeavesThePast(t *testing.T) {
	onFinanceDay(t, "2026-11-20")
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 100000, "day": "2026-11-01"})
	addEntry(t, router, m, map[string]any{"kind": "income", "amount": 100000, "day": "2026-12-01"})

	onFinanceDay(t, "2026-12-07")
	addEnvelope(t, router, m, map[string]any{"name": "Sorties", "category": "leisure", "share_percent": 5})

	require.Equal(t, int64(0), plannedIn(t, router, m, "2026-11", "Sorties"))
	require.Equal(t, int64(5000), plannedIn(t, router, m, "2026-12", "Sorties"))
}

func TestAnEnvelopeShareIsChecked(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	signFinances(t, router, m, "XAF")

	for name, body := range map[string]map[string]any{
		"two shares":       {"name": "A", "share_percent": 10, "share_amount": 1000},
		"percent of 0":     {"name": "A", "share_percent": 0},
		"percent over 100": {"name": "A", "share_percent": 101},
		"amount of 0":      {"name": "A", "share_amount": 0},
		"unknown category": {"name": "A", "category": "holidays"},
	} {
		response := send(t, router, http.MethodPost, m.Token, "/v1/finances/envelopes", body)
		require.Equal(t, http.StatusBadRequest, response.Code, "%s: %s", name, response.Body.String())
	}

	envelope := addEnvelope(t, router, m, map[string]any{"name": "A"})
	refused := send(t, router, http.MethodPut, m.Token, fmt.Sprintf("/v1/finances/envelopes/%d", envelope.ID), map[string]any{"name": "A", "share_percent": 10, "share_amount": 1000})
	require.Equal(t, http.StatusBadRequest, refused.Code, refused.Body.String())
}

func TestTheOfferingPercentIsKeptInTheProfile(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	require.Nil(t, signFinances(t, router, m, "XAF").OfferingPercent)

	body := map[string]any{"currency": "XAF", "tithe_commitment": true, "savings_percent": 10, "offering_percent": 5}
	saved := send(t, router, http.MethodPut, m.Token, "/v1/finances/profile", body)
	require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())
	require.Equal(t, int32(5), *decode[financeProfileResponse](t, saved).OfferingPercent)
	read := decode[financeProfileResponse](t, send(t, router, http.MethodGet, m.Token, "/v1/finances/profile", nil))
	require.Equal(t, int32(5), *read.OfferingPercent)

	body["offering_percent"] = 101
	require.Equal(t, http.StatusBadRequest, send(t, router, http.MethodPut, m.Token, "/v1/finances/profile", body).Code)
}

func TestStarterEnvelopesCarryTheirCategory(t *testing.T) {
	router := newTestRouter(t)
	m := registerMember(t, router, nil)
	response := send(t, router, http.MethodPut, m.Token, "/v1/finances/profile", map[string]any{
		"currency": "XAF",
		// an app of before sends names alone
		"starter_envelopes": []any{map[string]any{"name": "Logement", "category": "housing"}, "Divers"},
	})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	envelopes := decode[[]financeEnvelopeResponse](t, send(t, router, http.MethodGet, m.Token, "/v1/finances/envelopes", nil))
	require.Len(t, envelopes, 2)
	require.Equal(t, "housing", *envelopes[0].Category)
	require.Equal(t, "Divers", envelopes[1].Name)
	require.Nil(t, envelopes[1].Category)

	refused := send(t, router, http.MethodPut, registerMember(t, router, nil).Token, "/v1/finances/profile", map[string]any{
		"currency": "XAF", "starter_envelopes": []any{map[string]any{"name": "Logement", "category": "holidays"}},
	})
	require.Equal(t, http.StatusBadRequest, refused.Code, refused.Body.String())
}

func TestAnAuthorityReadsThePlanOfTheShares(t *testing.T) {
	onFinanceDay(t, "2026-12-07")
	router := newTestRouter(t)
	grace := registerMember(t, router, nil)
	paul := registerMember(t, router, nil)
	signFinances(t, router, grace, "XAF")
	link := chooseAuthority(t, router, grace, paul, false)
	shareFinances(t, router, grace, link.ID, true)
	house := addEnvelope(t, router, grace, map[string]any{"name": "Maison", "share_percent": 20})
	addEntry(t, router, grace, map[string]any{"kind": "income", "amount": 100000, "day": "2026-12-01"})
	addEntry(t, router, grace, map[string]any{"kind": "expense", "amount": 20000, "day": "2026-12-02", "envelope_id": house.ID})

	shared := func() map[string]any {
		response := send(t, router, http.MethodGet, paul.Token, fmt.Sprintf("/v1/disciples/%d/finances?month=2026-12", link.ID), nil)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		return decode[map[string]any](t, response)
	}
	require.Equal(t, true, shared()["budget_kept"])

	addEntry(t, router, grace, map[string]any{"kind": "expense", "amount": 1, "day": "2026-12-03", "envelope_id": house.ID})
	require.Equal(t, false, shared()["budget_kept"])
}
