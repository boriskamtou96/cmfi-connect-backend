package api

import (
	"database/sql"
	"testing"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/stretchr/testify/require"
)

func TestTitheCarriesOverToTheNextMonth(t *testing.T) {
	profile := db.FinanceProfile{}

	// December: 100 000 earned, nothing given yet: 10 000 due, not late
	december := buildFinanceReport(financeTotals{Income: 100000, IncomeToEnd: 100000}, profile, nil, debtTotals{})
	require.Equal(t, int64(10000), december.TitheDue)
	require.True(t, *december.TitheFaithful)

	// January: December's tithe given on the 5th: nothing due, faithful
	january := buildFinanceReport(financeTotals{Tithe: 10000, IncomeBefore: 100000, IncomeToEnd: 100000, TitheToEnd: 10000}, profile, nil, debtTotals{})
	require.Equal(t, int64(0), january.TitheDue)
	require.True(t, *january.TitheFaithful)

	// November's income never tithed: December is not faithful
	late := buildFinanceReport(financeTotals{IncomeBefore: 50000, IncomeToEnd: 50000}, profile, nil, debtTotals{})
	require.False(t, *late.TitheFaithful)
	require.Equal(t, int64(5000), late.TitheDue)

	// given ahead: a negative due, kept for later
	ahead := buildFinanceReport(financeTotals{Income: 10000, Tithe: 3000, IncomeToEnd: 10000, TitheToEnd: 3000}, profile, nil, debtTotals{})
	require.Equal(t, int64(-2000), ahead.TitheDue)

	// no income noted yet: nothing to say
	require.Nil(t, buildFinanceReport(financeTotals{}, profile, nil, debtTotals{}).TitheFaithful)
}

func TestTenthRoundsToTheNearest(t *testing.T) {
	require.Equal(t, int64(2), tenth(15))
	require.Equal(t, int64(1), tenth(14))
	require.Equal(t, int64(0), tenth(0))
}

func TestPercentsAndBudget(t *testing.T) {
	profile := db.FinanceProfile{SavingsPercent: sql.NullInt16{Int16: 10, Valid: true}, SavingsStart: 20000}
	report := buildFinanceReport(
		financeTotals{Income: 100000, Tithe: 10000, Offering: 2000, Expense: 30000, Saving: 8000, Withdrawal: 3000, IncomeToEnd: 100000, TitheToEnd: 10000, SavingsToEnd: 5000},
		profile,
		[]envelopeMonth{{Name: "Nourriture", Planned: 25000, Spent: 30000}, {Name: "Logement", Planned: 50000}},
		debtTotals{},
	)
	require.Equal(t, 12.0, *report.GivenPercent)
	require.Equal(t, int64(5000), report.Saved)
	require.Equal(t, 5.0, *report.SavedPercent)
	require.Equal(t, int32(10), *report.SavingsTargetPercent)
	require.Equal(t, int64(25000), report.SavingsBalance)
	require.True(t, report.HasSavings)
	require.False(t, *report.BudgetKept)
	require.Equal(t, int64(30000), report.Expenses)

	// kept: every planned envelope within its budget (an unplanned one doesn't count)
	kept := buildFinanceReport(financeTotals{}, profile,
		[]envelopeMonth{{Planned: 25000, Spent: 25000}, {Planned: 0, Spent: 4000}}, debtTotals{})
	require.True(t, *kept.BudgetKept)

	// no income: no percent; no envelope planned: nothing to say about the budget
	empty := buildFinanceReport(financeTotals{}, db.FinanceProfile{}, []envelopeMonth{{Spent: 4000}}, debtTotals{})
	require.Nil(t, empty.GivenPercent)
	require.Nil(t, empty.SavedPercent)
	require.Nil(t, empty.BudgetKept)
	require.Nil(t, empty.SavingsTargetPercent)
	require.False(t, empty.HasSavings)

	require.Equal(t, 33.3, *financePercent(1, 3))
}

func TestInDebtFollowsTheDebtsThenTheProfile(t *testing.T) {
	saysInDebt := db.FinanceProfile{InDebt: true}

	// no debt noted: the member's answer
	require.True(t, buildFinanceReport(financeTotals{}, saysInDebt, nil, debtTotals{}).InDebt)
	require.False(t, buildFinanceReport(financeTotals{}, db.FinanceProfile{}, nil, debtTotals{}).InDebt)

	// debts noted: they decide
	paying := buildFinanceReport(financeTotals{}, db.FinanceProfile{}, nil, debtTotals{Left: 30000, Repaid: 20000, Open: 1, Closed: 1})
	require.True(t, paying.InDebt)
	require.True(t, paying.DebtsGoingDown)
	require.Equal(t, int64(30000), paying.DebtsLeft)
	require.Equal(t, int64(20000), paying.DebtsRepaid)
	require.Equal(t, int64(1), paying.DebtsClosed)

	free := buildFinanceReport(financeTotals{}, saysInDebt, nil, debtTotals{Repaid: 0, Closed: 2})
	require.False(t, free.InDebt)
	require.False(t, free.DebtsGoingDown)
}

func TestParseMonth(t *testing.T) {
	start, next, err := parseMonth("2026-12")
	require.NoError(t, err)
	require.Equal(t, "2026-12-01", start.Format("2006-01-02"))
	require.Equal(t, "2027-01-01", next.Format("2006-01-02"))

	for _, bad := range []string{"2026-13", "26-12", "", "2026-1", "2026-12-01"} {
		_, _, err := parseMonth(bad)
		require.Error(t, err, bad)
	}
}
