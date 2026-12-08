package api

import (
	"fmt"
	"math"
	"regexp"
	"time"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
)

// The balance of a month of Mes finances (section 10 « Finances » of the
// monthly sheet of the Imitateurs de ZTF), computed from what the member
// noted, never stored: the member reads it with the amounts, their
// authorities in percents and yes/no, the admins in counts.

// financeTotals: the sums FinanceTotals gives for a month.
type financeTotals struct {
	Income, Tithe, Offering, Expense, Saving, Withdrawal int64
	// the incomes before the month, then up to its end; the tithes up to its end
	IncomeBefore, IncomeToEnd, TitheToEnd int64
	// the savings put aside minus taken back, up to the end of the month
	SavingsToEnd int64
}

// debtTotals: the debts at the end of the month (DebtTotals).
type debtTotals struct {
	Left, Repaid int64
	Open, Closed int64
}

// envelopeMonth: an envelope in a month, what was planned and spent.
type envelopeMonth struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Position int32  `json:"position"`
	Archived bool   `json:"archived"`
	// what it is for, null until chosen
	Category *string `json:"category"`
	// its share of the month: a percent of the incomes or a fixed amount;
	// neither when it is planned by hand
	SharePercent *int32 `json:"share_percent"`
	ShareAmount  *int64 `json:"share_amount"`
	// it has a share, and this month an amount of its own (typed, or kept
	// from before the share changed)
	Adjusted bool `json:"adjusted"`
	// the month's own amount, else what the share gives (0 by hand)
	Planned int64 `json:"planned"`
	Spent   int64 `json:"spent"`
}

type financeReport struct {
	Income   int64 `json:"income"`
	Tithe    int64 `json:"tithe"`
	Offering int64 `json:"offering"`
	Expenses int64 `json:"expenses"`
	// put aside minus taken back in the month
	Saved int64 `json:"saved"`
	// (tithe + offerings) / incomes, null without income
	GivenPercent *float64 `json:"given_percent"`
	// still to give, the months before included (negative: given ahead)
	TitheDue int64 `json:"tithe_due"`
	// the tithes up to the end of the month cover the incomes up to the end
	// of the month before (a month's incomes are tithed by the next one);
	// null while no income is noted
	TitheFaithful        *bool    `json:"tithe_faithful"`
	SavedPercent         *float64 `json:"saved_percent"`
	SavingsTargetPercent *int32   `json:"savings_target_percent"`
	SavingsBalance       int64    `json:"savings_balance"`
	HasSavings           bool     `json:"has_savings"`
	// no planned envelope overspent; null when none is planned
	BudgetKept     *bool `json:"budget_kept"`
	DebtsLeft      int64 `json:"debts_left"`
	DebtsRepaid    int64 `json:"debts_repaid"`
	DebtsGoingDown bool  `json:"debts_going_down"`
	DebtsClosed    int64 `json:"debts_closed"`
	// an open debt, or the member's answer while no debt is noted
	InDebt bool `json:"in_debt"`
}

// tenth is the tithe of [amount], rounded to the nearest.
func tenth(amount int64) int64 {
	return (amount + 5) / 10
}

// financePercent is part / whole in percent with one decimal, nil when whole is 0.
func financePercent(part, whole int64) *float64 {
	if whole == 0 {
		return nil
	}
	value := math.Round(float64(part)*1000/float64(whole)) / 10
	return &value
}

var monthPattern = regexp.MustCompile(`^\d{4}-\d{2}$`)

// parseMonth reads "YYYY-MM": the month's first day and the next month's.
func parseMonth(value string) (start, next time.Time, err error) {
	if !monthPattern.MatchString(value) {
		return start, next, fmt.Errorf("month: YYYY-MM")
	}
	start, err = time.Parse("2006-01", value)
	if err != nil {
		return start, next, fmt.Errorf("month: YYYY-MM")
	}
	return start, start.AddDate(0, 1, 0), nil
}

func buildFinanceReport(t financeTotals, profile db.FinanceProfile, envelopes []envelopeMonth, debts debtTotals) financeReport {
	report := financeReport{
		Income: t.Income, Tithe: t.Tithe, Offering: t.Offering, Expenses: t.Expense,
		Saved:          t.Saving - t.Withdrawal,
		TitheDue:       tenth(t.IncomeToEnd) - t.TitheToEnd,
		SavingsBalance: profile.SavingsStart + t.SavingsToEnd,
		DebtsLeft:      debts.Left,
		DebtsRepaid:    debts.Repaid,
		DebtsGoingDown: debts.Repaid > 0,
		DebtsClosed:    debts.Closed,
		InDebt:         debts.Open > 0 || (debts.Open+debts.Closed == 0 && profile.InDebt),
	}
	report.GivenPercent = financePercent(t.Tithe+t.Offering, t.Income)
	report.SavedPercent = financePercent(report.Saved, t.Income)
	report.HasSavings = report.SavingsBalance > 0 || profile.HasSavings
	if profile.SavingsPercent.Valid {
		target := int32(profile.SavingsPercent.Int16)
		report.SavingsTargetPercent = &target
	}
	if t.IncomeToEnd > 0 {
		faithful := t.TitheToEnd >= tenth(t.IncomeBefore)
		report.TitheFaithful = &faithful
	}
	planned, kept := false, true
	for _, envelope := range envelopes {
		if envelope.Planned > 0 {
			planned = true
			kept = kept && envelope.Spent <= envelope.Planned
		}
	}
	if planned {
		report.BudgetKept = &kept
	}
	return report
}
