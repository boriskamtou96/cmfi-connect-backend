package api

import (
	"math"
	"net/http"
	"sort"
	"strings"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/gin-gonic/gin"
)

// The admins' view of Mes finances: counts and percents by country for a
// month, never a name nor an amount. A group of fewer than
// minFinanceGroup members could be recognised: it is not shown, the small
// countries are put together in « Autres pays » (OTHER), and the total is
// left out when it would let a hidden group be found by subtraction.

const minFinanceGroup = 5

// memberFinanceRow: one member's month, with the country of their profile.
type memberFinanceRow struct {
	Country string
	Report  financeReport
}

type financeStatsGroup struct {
	// ISO code, OTHER for « Autres pays », "" for the total
	Country string `json:"country"`
	// fewer than minFinanceGroup members: no number at all
	Hidden bool `json:"hidden"`
	// the members who signed the commitments, and those who noted an income
	// in the month
	Members    *int64 `json:"members"`
	WithIncome *int64 `json:"with_income"`
	// in percent; null when fewer than minFinanceGroup members are counted
	TitheFaithful  *float64 `json:"tithe_faithful"`
	OfferingGiven  *float64 `json:"offering_given"`
	WithSavings    *float64 `json:"with_savings"`
	InDebt         *float64 `json:"in_debt"`
	DebtsGoingDown *float64 `json:"debts_going_down"`
	BudgetKept     *float64 `json:"budget_kept"`
	AverageGiven   *float64 `json:"average_given"`
}

type adminFinanceStatsResponse struct {
	Month     string              `json:"month"`
	Total     *financeStatsGroup  `json:"total"`
	Countries []financeStatsGroup `json:"countries"`
}

// share is count / of in percent, when at least minGroup are counted.
func share(count, of int64, minGroup int) *float64 {
	if of < int64(minGroup) {
		return nil
	}
	return financePercent(count, of)
}

func financeGroup(country string, rows []memberFinanceRow, minGroup int) financeStatsGroup {
	group := financeStatsGroup{Country: country}
	if len(rows) < minGroup {
		group.Hidden = true
		return group
	}
	var members, withIncome, tithed, faithful, offering, savings, inDebt, goingDown, planned, kept, givenCount int64
	var givenSum float64
	for _, row := range rows {
		report := row.Report
		members++
		if report.Income > 0 {
			withIncome++
		}
		if report.TitheFaithful != nil {
			tithed++
			if *report.TitheFaithful {
				faithful++
			}
		}
		if report.Offering > 0 {
			offering++
		}
		if report.HasSavings {
			savings++
		}
		if report.InDebt {
			inDebt++
			if report.DebtsGoingDown {
				goingDown++
			}
		}
		if report.BudgetKept != nil {
			planned++
			if *report.BudgetKept {
				kept++
			}
		}
		if report.GivenPercent != nil {
			givenCount++
			givenSum += *report.GivenPercent
		}
	}
	group.Members, group.WithIncome = &members, &withIncome
	group.TitheFaithful = share(faithful, tithed, minGroup)
	group.OfferingGiven = share(offering, members, minGroup)
	group.WithSavings = share(savings, members, minGroup)
	group.InDebt = share(inDebt, members, minGroup)
	group.DebtsGoingDown = share(goingDown, inDebt, minGroup)
	group.BudgetKept = share(kept, planned, minGroup)
	if givenCount >= int64(minGroup) {
		average := math.Round(givenSum/float64(givenCount)*10) / 10
		group.AverageGiven = &average
	}
	return group
}

// groupFinanceStats: the countries (the biggest first, OTHER last), and the
// total when no group is hidden.
func groupFinanceStats(rows []memberFinanceRow, minGroup int) (*financeStatsGroup, []financeStatsGroup) {
	byCountry := map[string][]memberFinanceRow{}
	for _, row := range rows {
		byCountry[row.Country] = append(byCountry[row.Country], row)
	}
	var others []memberFinanceRow
	countries := []financeStatsGroup{}
	for country, members := range byCountry {
		if country == "" || len(members) < minGroup {
			others = append(others, members...)
			continue
		}
		countries = append(countries, financeGroup(country, members, minGroup))
	}
	sort.Slice(countries, func(i, j int) bool {
		if *countries[i].Members != *countries[j].Members {
			return *countries[i].Members > *countries[j].Members
		}
		return countries[i].Country < countries[j].Country
	})
	hidden := false
	if len(others) > 0 {
		other := financeGroup("OTHER", others, minGroup)
		hidden = other.Hidden
		countries = append(countries, other)
	}
	if hidden || len(rows) == 0 {
		return nil, countries
	}
	total := financeGroup("", rows, minGroup)
	return &total, countries
}

// GET /v1/admin/finances/stats?month=YYYY-MM&country=CM: the month's counts
// (this month by default), for all the countries or one.
func (s *Server) adminFinanceStats(c *gin.Context) {
	start, next, err := parseMonth(c.DefaultQuery("month", today().Format("2006-01")))
	if err != nil {
		badRequestError(c, err)
		return
	}
	country := strings.ToUpper(strings.TrimSpace(c.Query("country")))
	profiles, err := s.store.ListFinanceProfilesWithCountry(c)
	if err != nil {
		internalServerError(c, err)
		return
	}
	rows := []memberFinanceRow{}
	for _, p := range profiles {
		if country != "" && p.Country != country {
			continue
		}
		profile := db.FinanceProfile{
			UserID: p.UserID, Currency: p.Currency, BudgetCommitment: p.BudgetCommitment,
			TitheCommitment: p.TitheCommitment, OfferingCommitment: p.OfferingCommitment,
			SavingsPercent: p.SavingsPercent, HasSavings: p.HasSavings, SavingsStart: p.SavingsStart,
			InDebt: p.InDebt, DebtSteps: p.DebtSteps, CommittedAt: p.CommittedAt, UpdatedAt: p.UpdatedAt,
		}
		report, _, err := s.financeMonthReport(c, p.UserID, profile, start, next, false)
		if err != nil {
			internalServerError(c, err)
			return
		}
		rows = append(rows, memberFinanceRow{Country: p.Country, Report: report})
	}
	response := adminFinanceStatsResponse{Month: start.Format("2006-01"), Countries: []financeStatsGroup{}}
	if country != "" {
		// one country: shown only when big enough, never a total
		if len(rows) > 0 {
			response.Countries = []financeStatsGroup{financeGroup(country, rows, minFinanceGroup)}
		}
	} else {
		response.Total, response.Countries = groupFinanceStats(rows, minFinanceGroup)
	}
	apiResponse(c, http.StatusOK, response)
}
