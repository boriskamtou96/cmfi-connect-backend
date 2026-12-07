package api

import (
	"fmt"
	"net/http"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
)

func shareFinances(t *testing.T, router http.Handler, disciple member, authorityID int64, shares bool) authorityResponse {
	t.Helper()
	response := send(t, router, http.MethodPut, disciple.Token, fmt.Sprintf("/v1/authorities/%d/finance-sharing", authorityID), map[string]any{"shares": shares})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[authorityResponse](t, response)
}

func TestFinancesAreNotSharedByDefault(t *testing.T) {
	router := newTestRouter(t)
	grace := registerMember(t, router, nil)
	paul := registerMember(t, router, nil)
	signFinances(t, router, grace, "XAF")
	link := chooseAuthority(t, router, grace, paul, true)
	require.False(t, link.SharesFinances)
	require.True(t, link.SharesRegularity, "the reports are shared, the finances are not")

	refused := send(t, router, http.MethodGet, paul.Token, fmt.Sprintf("/v1/disciples/%d/finances?month=2026-12", link.ID), nil)
	require.Equal(t, http.StatusForbidden, refused.Code, refused.Body.String())
	require.Equal(t, "FINANCES_NOT_SHARED", errorCode(t, refused))

	// turned on, then off again
	require.True(t, shareFinances(t, router, grace, link.ID, true).SharesFinances)
	require.False(t, shareFinances(t, router, grace, link.ID, false).SharesFinances)
	require.Equal(t, http.StatusForbidden, send(t, router, http.MethodGet, paul.Token, fmt.Sprintf("/v1/disciples/%d/finances", link.ID), nil).Code)
}

func TestASharedBalanceHasNoAmounts(t *testing.T) {
	router := newTestRouter(t)
	grace := registerMember(t, router, nil)
	paul := registerMember(t, router, nil)
	signFinances(t, router, grace, "XAF", "Nourriture")
	link := chooseAuthority(t, router, grace, paul, false)

	// shared before any commitment… is shared once they sign: here, already signed
	addEntry(t, router, grace, map[string]any{"kind": "income", "amount": 100000, "day": "2026-12-01"})
	addEntry(t, router, grace, map[string]any{"kind": "tithe", "amount": 10000, "day": "2026-12-02"})
	addEntry(t, router, grace, map[string]any{"kind": "offering", "amount": 2000, "day": "2026-12-02"})
	addDebt(t, router, grace, "Tonton Jean", 20000)
	shareFinances(t, router, grace, link.ID, true)

	response := send(t, router, http.MethodGet, paul.Token, fmt.Sprintf("/v1/disciples/%d/finances?month=2026-12", link.ID), nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	shared := decode[map[string]any](t, response)
	keys := make([]string, 0, len(shared))
	for key := range shared {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	require.Equal(t, []string{
		"budget_kept", "commitments", "debts_going_down", "given_percent", "has_savings", "in_debt",
		"month", "offering_given", "saved_percent", "savings_target_percent", "tithe_faithful",
	}, keys, "percents and yes/no only, never an amount")
	require.Equal(t, 12.0, shared["given_percent"])
	require.Equal(t, true, shared["tithe_faithful"])
	require.Equal(t, true, shared["offering_given"])
	require.Equal(t, true, shared["in_debt"])
	require.Equal(t, "2026-12", shared["month"])
	require.Equal(t, map[string]any{"budget": true, "tithe": true, "offering": true}, shared["commitments"])

	require.Equal(t, http.StatusBadRequest, send(t, router, http.MethodGet, paul.Token, fmt.Sprintf("/v1/disciples/%d/finances?month=2026-13", link.ID), nil).Code)
}

func TestOnlyTheChosenAuthoritySeesTheBalance(t *testing.T) {
	router := newTestRouter(t)
	grace := registerMember(t, router, nil)
	paul := registerMember(t, router, nil)
	stranger := registerMember(t, router, nil)
	signFinances(t, router, grace, "XAF")
	link := chooseAuthority(t, router, grace, paul, false)
	shareFinances(t, router, grace, link.ID, true)

	require.Equal(t, http.StatusNotFound, send(t, router, http.MethodGet, stranger.Token, fmt.Sprintf("/v1/disciples/%d/finances", link.ID), nil).Code)
	require.Equal(t, http.StatusNotFound, send(t, router, http.MethodGet, grace.Token, fmt.Sprintf("/v1/disciples/%d/finances", link.ID), nil).Code)
	// only the member turns it on
	require.Equal(t, http.StatusNotFound, send(t, router, http.MethodPut, paul.Token, fmt.Sprintf("/v1/authorities/%d/finance-sharing", link.ID), map[string]any{"shares": false}).Code)

	// a member who shares but never signed: nothing to show
	silent := registerMember(t, router, nil)
	silentLink := chooseAuthority(t, router, silent, paul, false)
	shareFinances(t, router, silent, silentLink.ID, true)
	require.Equal(t, http.StatusNotFound, send(t, router, http.MethodGet, paul.Token, fmt.Sprintf("/v1/disciples/%d/finances", silentLink.ID), nil).Code)
}
