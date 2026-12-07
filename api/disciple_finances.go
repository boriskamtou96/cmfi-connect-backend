package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/token"
	"github.com/gin-gonic/gin"
)

// What an authority sees of a disciple's finances, when the disciple shares
// them with them: the month's balance in percents and yes/no, and the
// commitments. Never an amount, an envelope or a creditor.

type financeCommitments struct {
	Budget   bool `json:"budget"`
	Tithe    bool `json:"tithe"`
	Offering bool `json:"offering"`
}

type discipleFinancesResponse struct {
	Month                string             `json:"month"`
	GivenPercent         *float64           `json:"given_percent"`
	TitheFaithful        *bool              `json:"tithe_faithful"`
	OfferingGiven        bool               `json:"offering_given"`
	HasSavings           bool               `json:"has_savings"`
	SavedPercent         *float64           `json:"saved_percent"`
	SavingsTargetPercent *int32             `json:"savings_target_percent"`
	InDebt               bool               `json:"in_debt"`
	DebtsGoingDown       bool               `json:"debts_going_down"`
	BudgetKept           *bool              `json:"budget_kept"`
	Commitments          financeCommitments `json:"commitments"`
}

type authorityFinanceSharingRequest struct {
	Shares *bool `json:"shares" binding:"required"`
}

// PUT /v1/authorities/:id/finance-sharing: whether the signed-in member shares
// their monthly finance balance with this authority (off until turned on).
func (s *Server) setAuthorityFinanceSharing(c *gin.Context) {
	authority, ok := s.ownAuthority(c)
	if !ok {
		return
	}
	var req authorityFinanceSharingRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequestError(c, err)
		return
	}
	updated, err := s.store.SetAuthorityFinanceSharing(c, db.SetAuthorityFinanceSharingParams{
		ID: authority.ID, UserID: authority.UserID, SharesFinances: *req.Shares,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Authority")
			return
		}
		internalServerError(c, err)
		return
	}
	responses, err := s.authorityResponses(c, []db.Authority{updated})
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, responses[0])
}

// GET /v1/disciples/:id/finances?month=YYYY-MM (this month by default): the
// finance balance of a member who chose the signed-in member as one of their
// authorities ([id] is that authority). 403 FINANCES_NOT_SHARED when they
// don't share it, 404 when they never signed the commitments.
func (s *Server) getDiscipleFinances(c *gin.Context) {
	var uri discipleReportsURI
	if err := c.ShouldBindUri(&uri); err != nil {
		badRequestError(c, err)
		return
	}
	authUser := c.MustGet(authorizationPayloadKey).(*token.Payload)

	// only the member asked, once they accepted; anyone else gets a 404
	authority, err := s.store.GetAuthorityById(c, uri.ID)
	if err != nil || !authority.LinkedUserID.Valid ||
		authority.LinkedUserID.Int64 != authUser.ID || authority.Status != authorityAccepted {
		if err == nil || errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Disciple")
		} else {
			internalServerError(c, err)
		}
		return
	}
	if !authority.SharesFinances {
		c.JSON(http.StatusForbidden, NewErrorResponse(http.StatusForbidden, "FINANCES_NOT_SHARED",
			fmt.Errorf("this member doesn't share their finances with you")))
		return
	}
	start, next, err := parseMonth(c.DefaultQuery("month", today().Format("2006-01")))
	if err != nil {
		badRequestError(c, err)
		return
	}
	profile, err := s.store.GetFinanceProfile(c, authority.UserID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Finance profile")
			return
		}
		internalServerError(c, err)
		return
	}
	report, _, err := s.financeMonthReport(c, authority.UserID, profile, start, next, false)
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, discipleFinancesResponse{
		Month:                start.Format("2006-01"),
		GivenPercent:         report.GivenPercent,
		TitheFaithful:        report.TitheFaithful,
		OfferingGiven:        report.Offering > 0,
		HasSavings:           report.HasSavings,
		SavedPercent:         report.SavedPercent,
		SavingsTargetPercent: report.SavingsTargetPercent,
		InDebt:               report.InDebt,
		DebtsGoingDown:       report.DebtsGoingDown,
		BudgetKept:           report.BudgetKept,
		Commitments: financeCommitments{
			Budget: profile.BudgetCommitment, Tithe: profile.TitheCommitment, Offering: profile.OfferingCommitment,
		},
	})
}
