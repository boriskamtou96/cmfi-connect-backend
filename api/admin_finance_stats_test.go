package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func financeRows(country string, n int, report financeReport) []memberFinanceRow {
	rows := make([]memberFinanceRow, n)
	for i := range rows {
		rows[i] = memberFinanceRow{Country: country, Report: report}
	}
	return rows
}

func TestSmallFinanceGroupsAreHidden(t *testing.T) {
	faithful, given := true, 12.0
	tithing := financeReport{Income: 100000, Tithe: 10000, Offering: 2000, TitheFaithful: &faithful, GivenPercent: &given}

	// 6 in Cameroon, 2 in Gabon: Gabon would be recognised, so no total
	rows := append(financeRows("CM", 6, tithing), financeRows("GA", 2, tithing)...)
	total, countries := groupFinanceStats(rows, 5)
	require.Nil(t, total)
	require.Len(t, countries, 2)
	require.Equal(t, "CM", countries[0].Country)
	require.False(t, countries[0].Hidden)
	require.Equal(t, int64(6), *countries[0].Members)
	require.Equal(t, 100.0, *countries[0].TitheFaithful)
	require.Equal(t, 100.0, *countries[0].OfferingGiven)
	require.Equal(t, 12.0, *countries[0].AverageGiven)
	require.Equal(t, "OTHER", countries[1].Country)
	require.True(t, countries[1].Hidden)
	require.Nil(t, countries[1].Members)
	require.Nil(t, countries[1].TitheFaithful)

	// 3 in Gabon and 3 in Côte d'Ivoire: together they make « Autres pays »
	rows = append(financeRows("CM", 6, tithing), append(financeRows("GA", 3, tithing), financeRows("CI", 3, financeReport{})...)...)
	total, countries = groupFinanceStats(rows, 5)
	require.NotNil(t, total)
	require.Equal(t, int64(12), *total.Members)
	require.Equal(t, int64(9), *total.WithIncome)
	require.Equal(t, "OTHER", countries[1].Country)
	require.Equal(t, int64(6), *countries[1].Members)
	require.Nil(t, countries[1].TitheFaithful, "only 3 of them have incomes: too few to say")

	// a percent over fewer than 5 is not shown
	rows = append(financeRows("CM", 4, tithing), financeRows("CM", 3, financeReport{})...)
	_, countries = groupFinanceStats(rows, 5)
	require.Equal(t, int64(7), *countries[0].Members)
	require.Nil(t, countries[0].TitheFaithful)
	require.Equal(t, 57.1, *countries[0].OfferingGiven)

	// nobody: nothing
	total, countries = groupFinanceStats(nil, 5)
	require.Nil(t, total)
	require.Empty(t, countries)
}

func TestFinanceStatsAreForAdmins(t *testing.T) {
	router := newTestRouter(t)
	admin := staffAdmin(t, router)
	boris := registerMember(t, router, nil)
	signFinances(t, router, boris, "XAF")

	require.Equal(t, http.StatusForbidden, send(t, router, http.MethodGet, boris.Token, "/v1/admin/finances/stats", nil).Code)

	response := send(t, router, http.MethodGet, admin.Token, "/v1/admin/finances/stats", nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	stats := decode[adminFinanceStatsResponse](t, response)
	require.Equal(t, today().Format("2006-01"), stats.Month)
	require.NotNil(t, stats.Countries)

	one := decode[adminFinanceStatsResponse](t, send(t, router, http.MethodGet, admin.Token, "/v1/admin/finances/stats?month=2026-12&country=zz", nil))
	require.Equal(t, "2026-12", one.Month)
	require.Nil(t, one.Total)
	require.Empty(t, one.Countries, "a country nobody signed in")

	require.Equal(t, http.StatusBadRequest, send(t, router, http.MethodGet, admin.Token, "/v1/admin/finances/stats?month=2026-13", nil).Code)
}
