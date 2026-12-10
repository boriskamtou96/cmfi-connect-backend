package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/token"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Creations sent again: the app notes offline and sends its queue when the
// network is back, so a creation whose answer was lost comes a second time.
// With the id the phone chose for it (client_id, optional), the server gives
// back the row it already made instead of a new one.

// nullClientID is the phone's id as the database keeps it.
func nullClientID(id *uuid.UUID) uuid.NullUUID {
	if id == nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: *id, Valid: true}
}

// answeredMade answers with what was already made for [clientID], if
// anything: true when it answered (the row, or an error).
func answeredMade[T any](c *gin.Context, clientID *uuid.UUID, find func(uuid.UUID) (T, error), answer func(T)) bool {
	if clientID == nil {
		return false
	}
	made, err := find(*clientID)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		internalServerError(c, err)
		return true
	}
	answer(made)
	return true
}

// Mes finances: the commitments of the « Imitateurs de ZTF dans les
// Finances », the money a member notes (incomes, tithe, offerings, expenses in
// envelopes, savings), their debts, and the month's balance. All of it is the
// member's own: no route here answers anyone else, and no amount is logged.

// financeCurrencies: the currencies a member can keep their accounts in, and
// their minor digits (amounts are integers in that unit).
var financeCurrencies = map[string]int{
	"XAF": 0, "XOF": 0, "CDF": 2, "NGN": 2, "GHS": 2, "KES": 2,
	"ZAR": 2, "USD": 2, "EUR": 2, "GBP": 2, "CAD": 2, "CHF": 2,
}

var financeKinds = []string{"income", "tithe", "offering", "expense", "saving", "withdrawal"}

// financeCategories: what an envelope can be for (the app names them, and
// gives its advice from them).
var financeCategories = []string{"housing", "food", "transport", "utilities", "health",
	"education", "family", "clothing", "leisure", "other"}

// financeNow is the clock of Mes finances (a test sets it).
var financeNow = time.Now

// financeThisMonth is the 1st of the current month (UTC): where a share
// that changes starts to decide, the months before keeping their amounts.
func financeThisMonth() time.Time {
	now := financeNow().UTC()
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
}

const (
	maxFinanceAmount   = 1_000_000_000_000
	maxFinanceNote     = 120
	maxEnvelopeName    = 40
	maxEnvelopes       = 30
	maxDebtCreditor    = 60
	financeDebtSteps   = 6
	maxStarterEnvelope = 12
)

func checkFinanceAmount(name string, amount int64) error {
	if amount < 1 || amount > maxFinanceAmount {
		return fmt.Errorf("%s: 1 to %d", name, int64(maxFinanceAmount))
	}
	return nil
}

func checkFinanceNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > maxFinanceNote {
		return note, fmt.Errorf("note: %d characters at most", maxFinanceNote)
	}
	return note, nil
}

func checkEnvelopeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxEnvelopeName {
		return name, fmt.Errorf("name: 1 to %d characters", maxEnvelopeName)
	}
	return name, nil
}

// checkEnvelopeCategory: one of financeCategories, or none.
func checkEnvelopeCategory(category *string) (sql.NullString, error) {
	if category == nil || *category == "" {
		return sql.NullString{}, nil
	}
	if !slices.Contains(financeCategories, *category) {
		return sql.NullString{}, fmt.Errorf("category: one of %s", strings.Join(financeCategories, ", "))
	}
	return sql.NullString{String: *category, Valid: true}, nil
}

// pathID reads the id named [name] in the path; 404 when it isn't one.
func pathID(c *gin.Context, name, resource string) (int64, bool) {
	id, err := strconv.ParseInt(c.Param(name), 10, 64)
	if err != nil || id < 1 {
		resourceNotFoundError(c, resource)
		return 0, false
	}
	return id, true
}

func authUserID(c *gin.Context) int64 {
	return c.MustGet(authorizationPayloadKey).(*token.Payload).ID
}

// ——— the profile: the commitments ———

type financeProfileBody struct {
	Currency           string `json:"currency"`
	BudgetCommitment   bool   `json:"budget_commitment"`
	TitheCommitment    bool   `json:"tithe_commitment"`
	OfferingCommitment bool   `json:"offering_commitment"`
	SavingsPercent     *int32 `json:"savings_percent"`
	// the part of the incomes given as offerings (the tithe is always a tenth)
	OfferingPercent *int32 `json:"offering_percent"`
	HasSavings      bool   `json:"has_savings"`
	SavingsStart    int64  `json:"savings_start"`
	InDebt          bool   `json:"in_debt"`
	DebtSteps       []bool `json:"debt_steps"`
	// the envelopes to start with (in the member's language), used only while
	// they have none
	StarterEnvelopes []starterEnvelope `json:"starter_envelopes,omitempty"`
}

// starterEnvelope: an envelope to start with, and what it is for. An app of
// before sends its name alone.
type starterEnvelope struct {
	Name     string  `json:"name"`
	Category *string `json:"category"`
}

func (e *starterEnvelope) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		return json.Unmarshal(data, &e.Name)
	}
	type plain starterEnvelope
	return json.Unmarshal(data, (*plain)(e))
}

type financeProfileResponse struct {
	Currency           string    `json:"currency"`
	BudgetCommitment   bool      `json:"budget_commitment"`
	TitheCommitment    bool      `json:"tithe_commitment"`
	OfferingCommitment bool      `json:"offering_commitment"`
	SavingsPercent     *int32    `json:"savings_percent"`
	OfferingPercent    *int32    `json:"offering_percent"`
	HasSavings         bool      `json:"has_savings"`
	SavingsStart       int64     `json:"savings_start"`
	InDebt             bool      `json:"in_debt"`
	DebtSteps          []bool    `json:"debt_steps"`
	CommittedAt        time.Time `json:"committed_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

func toFinanceProfileResponse(profile db.FinanceProfile) financeProfileResponse {
	response := financeProfileResponse{
		Currency: profile.Currency, BudgetCommitment: profile.BudgetCommitment,
		TitheCommitment: profile.TitheCommitment, OfferingCommitment: profile.OfferingCommitment,
		HasSavings: profile.HasSavings, SavingsStart: profile.SavingsStart, InDebt: profile.InDebt,
		DebtSteps: profile.DebtSteps, CommittedAt: profile.CommittedAt, UpdatedAt: profile.UpdatedAt,
	}
	if profile.SavingsPercent.Valid {
		percent := int32(profile.SavingsPercent.Int16)
		response.SavingsPercent = &percent
	}
	if profile.OfferingPercent.Valid {
		percent := int32(profile.OfferingPercent.Int16)
		response.OfferingPercent = &percent
	}
	return response
}

func (body financeProfileBody) params(userID int64) (db.UpsertFinanceProfileParams, error) {
	params := db.UpsertFinanceProfileParams{
		UserID: userID, Currency: strings.ToUpper(strings.TrimSpace(body.Currency)),
		BudgetCommitment: body.BudgetCommitment, TitheCommitment: body.TitheCommitment,
		OfferingCommitment: body.OfferingCommitment, HasSavings: body.HasSavings,
		SavingsStart: body.SavingsStart, InDebt: body.InDebt, DebtSteps: body.DebtSteps,
	}
	if _, ok := financeCurrencies[params.Currency]; !ok {
		return params, fmt.Errorf("currency: one of %d ISO codes", len(financeCurrencies))
	}
	if body.SavingsPercent != nil {
		if *body.SavingsPercent < 0 || *body.SavingsPercent > 100 {
			return params, fmt.Errorf("savings_percent: 0 to 100")
		}
		params.SavingsPercent = sql.NullInt16{Int16: int16(*body.SavingsPercent), Valid: true}
	}
	if body.OfferingPercent != nil {
		if *body.OfferingPercent < 0 || *body.OfferingPercent > 100 {
			return params, fmt.Errorf("offering_percent: 0 to 100")
		}
		params.OfferingPercent = sql.NullInt16{Int16: int16(*body.OfferingPercent), Valid: true}
	}
	if body.SavingsStart < 0 || body.SavingsStart > maxFinanceAmount {
		return params, fmt.Errorf("savings_start: 0 to %d", int64(maxFinanceAmount))
	}
	if params.DebtSteps == nil {
		params.DebtSteps = make([]bool, financeDebtSteps)
	}
	if len(params.DebtSteps) != financeDebtSteps {
		return params, fmt.Errorf("debt_steps: %d ticks", financeDebtSteps)
	}
	if len(body.StarterEnvelopes) > maxStarterEnvelope {
		return params, fmt.Errorf("starter_envelopes: %d at most", maxStarterEnvelope)
	}
	for _, envelope := range body.StarterEnvelopes {
		if _, err := checkEnvelopeName(envelope.Name); err != nil {
			return params, fmt.Errorf("starter_envelopes: %w", err)
		}
		if _, err := checkEnvelopeCategory(envelope.Category); err != nil {
			return params, fmt.Errorf("starter_envelopes: %w", err)
		}
	}
	return params, nil
}

// GET /v1/finances/profile: the member's commitments; 404 before they signed.
func (s *Server) getFinanceProfile(c *gin.Context) {
	profile, err := s.store.GetFinanceProfile(c, authUserID(c))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Finance profile")
			return
		}
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, toFinanceProfileResponse(profile))
}

// PUT /v1/finances/profile: the commitments signed, or changed. The currency
// can't change once something is noted (409 CURRENCY_LOCKED).
func (s *Server) saveFinanceProfile(c *gin.Context) {
	var body financeProfileBody
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequestError(c, err)
		return
	}
	userID := authUserID(c)
	params, err := body.params(userID)
	if err != nil {
		badRequestError(c, err)
		return
	}
	current, err := s.store.GetFinanceProfile(c, userID)
	switch {
	case err == nil && current.Currency != params.Currency:
		records, err := s.store.CountFinanceRecords(c, userID)
		if err != nil {
			internalServerError(c, err)
			return
		}
		if records > 0 {
			c.JSON(http.StatusConflict, NewErrorResponse(http.StatusConflict, "CURRENCY_LOCKED",
				fmt.Errorf("the currency can't change once money is noted")))
			return
		}
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		internalServerError(c, err)
		return
	}
	profile, err := s.store.UpsertFinanceProfile(c, params)
	if err != nil {
		internalServerError(c, err)
		return
	}
	if len(body.StarterEnvelopes) > 0 {
		envelopes, err := s.store.ListFinanceEnvelopes(c, userID)
		if err != nil {
			internalServerError(c, err)
			return
		}
		if len(envelopes) == 0 {
			for _, starter := range body.StarterEnvelopes {
				name, _ := checkEnvelopeName(starter.Name)
				category, _ := checkEnvelopeCategory(starter.Category)
				if _, err := s.store.CreateFinanceEnvelope(c, db.CreateFinanceEnvelopeParams{UserID: userID, Name: name, Category: category}); err != nil {
					internalServerError(c, err)
					return
				}
			}
		}
	}
	apiResponse(c, http.StatusOK, toFinanceProfileResponse(profile))
}

// financeProfileOr409 is the member's profile; without one (commitments not
// signed yet) it answers 409 NO_FINANCE_PROFILE.
func (s *Server) financeProfileOr409(c *gin.Context) (db.FinanceProfile, bool) {
	profile, err := s.store.GetFinanceProfile(c, authUserID(c))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusConflict, NewErrorResponse(http.StatusConflict, "NO_FINANCE_PROFILE",
				fmt.Errorf("sign the commitments first")))
		} else {
			internalServerError(c, err)
		}
		return profile, false
	}
	return profile, true
}

// ——— the entries ———

type financeEntryBody struct {
	Kind       string `json:"kind"`
	Amount     int64  `json:"amount"`
	Day        string `json:"day"`
	EnvelopeID *int64 `json:"envelope_id"`
	Note       string `json:"note"`
	// at creation only: see nullClientID
	ClientID *uuid.UUID `json:"client_id"`
}

type financeEntryResponse struct {
	ID         int64     `json:"id"`
	Kind       string    `json:"kind"`
	Amount     int64     `json:"amount"`
	Day        string    `json:"day"`
	EnvelopeID *int64    `json:"envelope_id"`
	Note       string    `json:"note"`
	CreatedAt  time.Time `json:"created_at"`
}

func toFinanceEntryResponse(entry db.FinanceEntry) financeEntryResponse {
	response := financeEntryResponse{
		ID: entry.ID, Kind: entry.Kind, Amount: entry.Amount,
		Day: entry.Day.Format(time.DateOnly), Note: entry.Note, CreatedAt: entry.CreatedAt,
	}
	if entry.EnvelopeID.Valid {
		response.EnvelopeID = &entry.EnvelopeID.Int64
	}
	return response
}

// checked is the entry as the database takes it; an expense names one of the
// member's envelopes in use, nothing else does.
// checkedFinanceEntry checks [body]. Its envelope must be one of the
// member's in use; an archived one only when it is [kept], the envelope the
// entry is already in (a past expense stays correctable).
func (s *Server) checkedFinanceEntry(c *gin.Context, userID int64, body financeEntryBody, kept sql.NullInt64) (db.CreateFinanceEntryParams, error) {
	params := db.CreateFinanceEntryParams{UserID: userID, Kind: body.Kind, Amount: body.Amount}
	if !slices.Contains(financeKinds, body.Kind) {
		return params, fmt.Errorf("kind: one of %s", strings.Join(financeKinds, ", "))
	}
	if err := checkFinanceAmount("amount", body.Amount); err != nil {
		return params, err
	}
	day, err := time.Parse(time.DateOnly, body.Day)
	if err != nil {
		return params, fmt.Errorf("day: YYYY-MM-DD")
	}
	params.Day = day
	if params.Note, err = checkFinanceNote(body.Note); err != nil {
		return params, err
	}
	if (body.Kind == "expense") != (body.EnvelopeID != nil) {
		return params, fmt.Errorf("envelope_id: an expense's, and only an expense's")
	}
	if body.EnvelopeID != nil {
		envelope, err := s.store.GetFinanceEnvelope(c, db.GetFinanceEnvelopeParams{ID: *body.EnvelopeID, UserID: userID})
		if err != nil || (envelope.ArchivedAt.Valid && !(kept.Valid && kept.Int64 == envelope.ID)) {
			return params, fmt.Errorf("envelope_id: not one of your envelopes")
		}
		params.EnvelopeID = sql.NullInt64{Int64: envelope.ID, Valid: true}
	}
	return params, nil
}

// POST /v1/finances/entries: money noted.
func (s *Server) createFinanceEntry(c *gin.Context) {
	if _, ok := s.financeProfileOr409(c); !ok {
		return
	}
	var body financeEntryBody
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequestError(c, err)
		return
	}
	userID := authUserID(c)
	find := func(clientID uuid.UUID) (db.FinanceEntry, error) {
		return s.store.FinanceEntryByClientID(c, db.FinanceEntryByClientIDParams{UserID: userID, ClientID: clientID})
	}
	answer := func(entry db.FinanceEntry) { apiResponse(c, http.StatusCreated, toFinanceEntryResponse(entry)) }
	if answeredMade(c, body.ClientID, find, answer) {
		return
	}
	params, err := s.checkedFinanceEntry(c, userID, body, sql.NullInt64{})
	if err != nil {
		badRequestError(c, err)
		return
	}
	params.ClientID = nullClientID(body.ClientID)
	entry, err := s.store.CreateFinanceEntry(c, params)
	if err != nil {
		// the same creation, sent twice at once
		if isUniqueViolation(err, "finance_entries_client") && answeredMade(c, body.ClientID, find, answer) {
			return
		}
		internalServerError(c, err)
		return
	}
	answer(entry)
}

// PUT /v1/finances/entries/:id: money noted, changed.
func (s *Server) updateFinanceEntry(c *gin.Context) {
	id, ok := pathID(c, "id", "Entry")
	if !ok {
		return
	}
	var body financeEntryBody
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequestError(c, err)
		return
	}
	current, err := s.store.GetFinanceEntry(c, db.GetFinanceEntryParams{ID: id, UserID: authUserID(c)})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Entry")
			return
		}
		internalServerError(c, err)
		return
	}
	params, err := s.checkedFinanceEntry(c, authUserID(c), body, current.EnvelopeID)
	if err != nil {
		badRequestError(c, err)
		return
	}
	entry, err := s.store.UpdateFinanceEntry(c, db.UpdateFinanceEntryParams{
		ID: id, UserID: params.UserID, Kind: params.Kind, Amount: params.Amount,
		Day: params.Day, EnvelopeID: params.EnvelopeID, Note: params.Note,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Entry")
			return
		}
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, toFinanceEntryResponse(entry))
}

// DELETE /v1/finances/entries/:id
func (s *Server) deleteFinanceEntry(c *gin.Context) {
	id, ok := pathID(c, "id", "Entry")
	if !ok {
		return
	}
	rows, err := s.store.DeleteFinanceEntry(c, db.DeleteFinanceEntryParams{ID: id, UserID: authUserID(c)})
	if err != nil {
		internalServerError(c, err)
		return
	}
	if rows == 0 {
		resourceNotFoundError(c, "Entry")
		return
	}
	c.Status(http.StatusNoContent)
}

// ——— the envelopes and their budgets ———

// financeEnvelopeBody: the whole envelope, as it must be. Its share of the
// month is a percent of the incomes or a fixed amount, never both; without
// one it is planned by hand.
type financeEnvelopeBody struct {
	Name         string  `json:"name"`
	Position     int32   `json:"position"`
	Category     *string `json:"category"`
	SharePercent *int32  `json:"share_percent"`
	ShareAmount  *int64  `json:"share_amount"`
	// at creation only: see nullClientID
	ClientID *uuid.UUID `json:"client_id"`
}

// checked is the envelope as the database takes it.
func (body financeEnvelopeBody) checked() (name string, category sql.NullString, percent sql.NullInt16, amount sql.NullInt64, err error) {
	if name, err = checkEnvelopeName(body.Name); err != nil {
		return
	}
	if category, err = checkEnvelopeCategory(body.Category); err != nil {
		return
	}
	if body.SharePercent != nil && body.ShareAmount != nil {
		err = fmt.Errorf("share_percent or share_amount, not both")
		return
	}
	if body.SharePercent != nil {
		if *body.SharePercent < 1 || *body.SharePercent > 100 {
			err = fmt.Errorf("share_percent: 1 to 100")
			return
		}
		percent = sql.NullInt16{Int16: int16(*body.SharePercent), Valid: true}
	}
	if body.ShareAmount != nil {
		if err = checkFinanceAmount("share_amount", *body.ShareAmount); err != nil {
			return
		}
		amount = sql.NullInt64{Int64: *body.ShareAmount, Valid: true}
	}
	return
}

type financeEnvelopeResponse struct {
	ID           int64   `json:"id"`
	Name         string  `json:"name"`
	Position     int32   `json:"position"`
	Category     *string `json:"category"`
	SharePercent *int32  `json:"share_percent"`
	ShareAmount  *int64  `json:"share_amount"`
}

// envelopeShare reads what an envelope is for and its share, null where
// there is none.
func envelopeShare(category sql.NullString, percent sql.NullInt16, amount sql.NullInt64) (*string, *int32, *int64) {
	var c *string
	var p *int32
	var a *int64
	if category.Valid {
		c = &category.String
	}
	if percent.Valid {
		value := int32(percent.Int16)
		p = &value
	}
	if amount.Valid {
		a = &amount.Int64
	}
	return c, p, a
}

func toFinanceEnvelopeResponse(envelope db.FinanceEnvelope) financeEnvelopeResponse {
	response := financeEnvelopeResponse{ID: envelope.ID, Name: envelope.Name, Position: envelope.Position}
	response.Category, response.SharePercent, response.ShareAmount = envelopeShare(envelope.Category, envelope.SharePercent, envelope.ShareAmount)
	return response
}

// GET /v1/finances/envelopes: those in use, in their order.
func (s *Server) listFinanceEnvelopes(c *gin.Context) {
	envelopes, err := s.store.ListFinanceEnvelopes(c, authUserID(c))
	if err != nil {
		internalServerError(c, err)
		return
	}
	responses := make([]financeEnvelopeResponse, len(envelopes))
	for i, envelope := range envelopes {
		responses[i] = toFinanceEnvelopeResponse(envelope)
	}
	apiResponse(c, http.StatusOK, responses)
}

// POST /v1/finances/envelopes: a new envelope, last. With a share, it plans
// this month and the next ones, never the past.
func (s *Server) createFinanceEnvelope(c *gin.Context) {
	if _, ok := s.financeProfileOr409(c); !ok {
		return
	}
	var body financeEnvelopeBody
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequestError(c, err)
		return
	}
	userID := authUserID(c)
	find := func(clientID uuid.UUID) (db.FinanceEnvelope, error) {
		return s.store.FinanceEnvelopeByClientID(c, db.FinanceEnvelopeByClientIDParams{UserID: userID, ClientID: clientID})
	}
	answer := func(envelope db.FinanceEnvelope) {
		apiResponse(c, http.StatusCreated, toFinanceEnvelopeResponse(envelope))
	}
	if answeredMade(c, body.ClientID, find, answer) {
		return
	}
	name, category, percent, amount, err := body.checked()
	if err != nil {
		badRequestError(c, err)
		return
	}
	envelopes, err := s.store.ListFinanceEnvelopes(c, userID)
	if err != nil {
		internalServerError(c, err)
		return
	}
	if len(envelopes) >= maxEnvelopes {
		badRequestError(c, fmt.Errorf("%d envelopes at most", maxEnvelopes))
		return
	}
	envelope, err := s.store.CreateFinanceEnvelopeTx(c, db.CreateFinanceEnvelopeParams{
		UserID: userID, Name: name, Category: category, SharePercent: percent, ShareAmount: amount,
		ClientID: nullClientID(body.ClientID),
	}, financeThisMonth())
	if err != nil {
		if isUniqueViolation(err, "finance_envelopes_client") && answeredMade(c, body.ClientID, find, answer) {
			return
		}
		internalServerError(c, err)
		return
	}
	answer(envelope)
}

// PUT /v1/finances/envelopes/:id: the envelope as it must be now (name,
// place, what it is for, share). A share that changes decides from this month
// on; the months before keep what they had planned.
func (s *Server) updateFinanceEnvelope(c *gin.Context) {
	id, ok := pathID(c, "id", "Envelope")
	if !ok {
		return
	}
	var body financeEnvelopeBody
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequestError(c, err)
		return
	}
	name, category, percent, amount, err := body.checked()
	if err != nil {
		badRequestError(c, err)
		return
	}
	envelope, err := s.store.UpdateFinanceEnvelopeTx(c, db.UpdateFinanceEnvelopeParams{
		ID: id, UserID: authUserID(c), Name: name, Position: body.Position,
		Category: category, SharePercent: percent, ShareAmount: amount,
	}, financeThisMonth())
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Envelope")
			return
		}
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, toFinanceEnvelopeResponse(envelope))
}

// DELETE /v1/finances/envelopes/:id: gone; archived instead when expenses are
// in it, so the months they were noted in keep it.
func (s *Server) deleteFinanceEnvelope(c *gin.Context) {
	id, ok := pathID(c, "id", "Envelope")
	if !ok {
		return
	}
	userID := authUserID(c)
	envelope, err := s.store.GetFinanceEnvelope(c, db.GetFinanceEnvelopeParams{ID: id, UserID: userID})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Envelope")
			return
		}
		internalServerError(c, err)
		return
	}
	used, err := s.store.EnvelopeHasExpenses(c, sql.NullInt64{Int64: envelope.ID, Valid: true})
	if err != nil {
		internalServerError(c, err)
		return
	}
	if used {
		_, err = s.store.ArchiveFinanceEnvelope(c, db.ArchiveFinanceEnvelopeParams{ID: id, UserID: userID})
	} else {
		_, err = s.store.DeleteFinanceEnvelope(c, db.DeleteFinanceEnvelopeParams{ID: id, UserID: userID})
	}
	if err != nil {
		internalServerError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

type financeBudgetBody struct {
	Planned *int64 `json:"planned"`
}

// PUT /v1/finances/months/:month/envelopes/:id: what is planned in an
// envelope for that month (0 to plan nothing). For an envelope with a share,
// it is that month's own amount, and null gives the month back to the share.
func (s *Server) setFinanceBudget(c *gin.Context) {
	month, _, err := parseMonth(c.Param("month"))
	if err != nil {
		badRequestError(c, err)
		return
	}
	id, ok := pathID(c, "id", "Envelope")
	if !ok {
		return
	}
	var body financeBudgetBody
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequestError(c, err)
		return
	}
	if body.Planned != nil && (*body.Planned < 0 || *body.Planned > maxFinanceAmount) {
		badRequestError(c, fmt.Errorf("planned: 0 to %d", int64(maxFinanceAmount)))
		return
	}
	envelope, err := s.store.GetFinanceEnvelope(c, db.GetFinanceEnvelopeParams{ID: id, UserID: authUserID(c)})
	if err != nil || envelope.ArchivedAt.Valid {
		if err == nil || errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Envelope")
		} else {
			internalServerError(c, err)
		}
		return
	}
	if body.Planned == nil {
		if !envelope.SharePercent.Valid && !envelope.ShareAmount.Valid {
			badRequestError(c, fmt.Errorf("planned: an amount, for an envelope without a share"))
			return
		}
		if err := s.store.DeleteFinanceBudget(c, db.DeleteFinanceBudgetParams{EnvelopeID: id, Month: month}); err != nil {
			internalServerError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
		return
	}
	// the month takes the last budget first, then this envelope changes
	if err := s.store.CopyFinanceBudgets(c, db.CopyFinanceBudgetsParams{Month: month, UserID: envelope.UserID}); err != nil {
		internalServerError(c, err)
		return
	}
	if err := s.store.SetFinanceBudget(c, db.SetFinanceBudgetParams{EnvelopeID: id, Month: month, Planned: *body.Planned}); err != nil {
		internalServerError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// ——— the month ———

type financeMonthResponse struct {
	Month     string                 `json:"month"`
	Currency  string                 `json:"currency"`
	Report    financeReport          `json:"report"`
	Entries   []financeEntryResponse `json:"entries"`
	Envelopes []envelopeMonth        `json:"envelopes"`
}

// financeMonthReport computes [userID]'s balance of the month starting on
// [start], and its envelopes. When the member [opens] the month for the first
// time, its envelopes planned by hand take the budget of the last one before
// it; read by someone else (an authority, the admins), it reads that budget
// and writes nothing. An envelope with a share is planned by it, month by
// month.
func (s *Server) financeMonthReport(c *gin.Context, userID int64, profile db.FinanceProfile, start, next time.Time, opens bool) (financeReport, []envelopeMonth, error) {
	var envelopes []envelopeMonth
	if opens {
		if err := s.store.CopyFinanceBudgets(c, db.CopyFinanceBudgetsParams{Month: start, UserID: userID}); err != nil {
			return financeReport{}, nil, err
		}
		rows, err := s.store.MonthEnvelopes(c, db.MonthEnvelopesParams{UserID: userID, MonthStart: start, NextMonth: next})
		if err != nil {
			return financeReport{}, nil, err
		}
		for _, row := range rows {
			envelope := envelopeMonth{ID: row.ID, Name: row.Name, Position: row.Position,
				Archived: row.Archived, Adjusted: row.Adjusted, Planned: row.Planned, Spent: row.Spent}
			envelope.Category, envelope.SharePercent, envelope.ShareAmount = envelopeShare(row.Category, row.SharePercent, row.ShareAmount)
			envelopes = append(envelopes, envelope)
		}
	} else {
		rows, err := s.store.MonthEnvelopesAsIs(c, db.MonthEnvelopesAsIsParams{UserID: userID, MonthStart: start, NextMonth: next})
		if err != nil {
			return financeReport{}, nil, err
		}
		for _, row := range rows {
			envelope := envelopeMonth{ID: row.ID, Name: row.Name, Position: row.Position,
				Archived: row.Archived, Adjusted: row.Adjusted, Planned: row.Planned, Spent: row.Spent}
			envelope.Category, envelope.SharePercent, envelope.ShareAmount = envelopeShare(row.Category, row.SharePercent, row.ShareAmount)
			envelopes = append(envelopes, envelope)
		}
	}
	if envelopes == nil {
		envelopes = []envelopeMonth{}
	}
	totals, err := s.store.FinanceTotals(c, db.FinanceTotalsParams{UserID: userID, MonthStart: start, NextMonth: next})
	if err != nil {
		return financeReport{}, nil, err
	}
	debts, err := s.store.DebtTotals(c, db.DebtTotalsParams{UserID: userID, MonthStart: start, NextMonth: next})
	if err != nil {
		return financeReport{}, nil, err
	}
	report := buildFinanceReport(financeTotals{
		Income: totals.Income, Tithe: totals.Tithe, Offering: totals.Offering, Expense: totals.Expense,
		Saving: totals.Saving, Withdrawal: totals.Withdrawal, IncomeBefore: totals.IncomeBefore,
		IncomeToEnd: totals.IncomeToEnd, TitheToEnd: totals.TitheToEnd, SavingsToEnd: totals.SavingsToEnd,
	}, profile, envelopes, debtTotals{Left: debts.DebtsLeft, Repaid: debts.Repaid, Open: debts.Open, Closed: debts.Closed})
	return report, envelopes, nil
}

// GET /v1/finances/months/:month (YYYY-MM): the month for the screen: its
// balance, its envelopes, its entries (the newest first).
func (s *Server) getFinanceMonth(c *gin.Context) {
	start, next, err := parseMonth(c.Param("month"))
	if err != nil {
		badRequestError(c, err)
		return
	}
	profile, ok := s.financeProfileOr409(c)
	if !ok {
		return
	}
	report, envelopes, err := s.financeMonthReport(c, profile.UserID, profile, start, next, true)
	if err != nil {
		internalServerError(c, err)
		return
	}
	entries, err := s.store.ListFinanceEntries(c, db.ListFinanceEntriesParams{UserID: profile.UserID, FromDay: start, ToDay: next})
	if err != nil {
		internalServerError(c, err)
		return
	}
	responses := make([]financeEntryResponse, len(entries))
	for i, entry := range entries {
		responses[i] = toFinanceEntryResponse(entry)
	}
	apiResponse(c, http.StatusOK, financeMonthResponse{
		Month: start.Format("2006-01"), Currency: profile.Currency,
		Report: report, Entries: responses, Envelopes: envelopes,
	})
}

// ——— the debts ———

type debtBody struct {
	Creditor  string  `json:"creditor"`
	Amount    int64   `json:"amount"`
	StartedOn string  `json:"started_on"`
	DueOn     *string `json:"due_on"`
	Note      string  `json:"note"`
	// at creation only: see nullClientID
	ClientID *uuid.UUID `json:"client_id"`
}

type debtPaymentBody struct {
	Amount int64  `json:"amount"`
	PaidOn string `json:"paid_on"`
	// see nullClientID
	ClientID *uuid.UUID `json:"client_id"`
}

type debtPaymentResponse struct {
	ID     int64  `json:"id"`
	Amount int64  `json:"amount"`
	PaidOn string `json:"paid_on"`
}

type debtResponse struct {
	ID        int64   `json:"id"`
	Creditor  string  `json:"creditor"`
	Amount    int64   `json:"amount"`
	Paid      int64   `json:"paid"`
	Left      int64   `json:"left"`
	Closed    bool    `json:"closed"`
	StartedOn string  `json:"started_on"`
	DueOn     *string `json:"due_on"`
	Note      string  `json:"note"`
	// the newest first
	Payments []debtPaymentResponse `json:"payments"`
}

func toDebtResponse(id int64, creditor string, amount, paid int64, startedOn time.Time, dueOn sql.NullTime, note string, payments []db.DebtPayment) debtResponse {
	response := debtResponse{
		ID: id, Creditor: creditor, Amount: amount, Paid: paid, Left: max(amount-paid, 0),
		Closed: paid >= amount, StartedOn: startedOn.Format(time.DateOnly), Note: note,
		Payments: []debtPaymentResponse{},
	}
	if dueOn.Valid {
		day := dueOn.Time.Format(time.DateOnly)
		response.DueOn = &day
	}
	for _, payment := range payments {
		if payment.DebtID == id {
			response.Payments = append(response.Payments, debtPaymentResponse{
				ID: payment.ID, Amount: payment.Amount, PaidOn: payment.PaidOn.Format(time.DateOnly)})
		}
	}
	return response
}

// debtByID answers the member's debt [id] as it stands, or 404.
func (s *Server) debtByID(c *gin.Context, status int, id int64) {
	userID := authUserID(c)
	debt, err := s.store.GetDebt(c, db.GetDebtParams{ID: id, UserID: userID})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Debt")
			return
		}
		internalServerError(c, err)
		return
	}
	payments, err := s.store.ListDebtPayments(c, userID)
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, status, toDebtResponse(debt.ID, debt.Creditor, debt.Amount, debt.Paid, debt.StartedOn, debt.DueOn, debt.Note, payments))
}

func (body debtBody) checked() (creditor string, startedOn time.Time, dueOn sql.NullTime, note string, err error) {
	creditor = strings.TrimSpace(body.Creditor)
	if creditor == "" || utf8.RuneCountInString(creditor) > maxDebtCreditor {
		return creditor, startedOn, dueOn, note, fmt.Errorf("creditor: 1 to %d characters", maxDebtCreditor)
	}
	if err = checkFinanceAmount("amount", body.Amount); err != nil {
		return
	}
	if startedOn, err = time.Parse(time.DateOnly, body.StartedOn); err != nil {
		return creditor, startedOn, dueOn, note, fmt.Errorf("started_on: YYYY-MM-DD")
	}
	if body.DueOn != nil && *body.DueOn != "" {
		day, err := time.Parse(time.DateOnly, *body.DueOn)
		if err != nil {
			return creditor, startedOn, dueOn, note, fmt.Errorf("due_on: YYYY-MM-DD")
		}
		dueOn = sql.NullTime{Time: day, Valid: true}
	}
	note, err = checkFinanceNote(body.Note)
	return
}

// GET /v1/finances/debts: the open debts first, the smallest left first, then
// the settled ones.
func (s *Server) listDebts(c *gin.Context) {
	userID := authUserID(c)
	debts, err := s.store.ListDebts(c, userID)
	if err != nil {
		internalServerError(c, err)
		return
	}
	payments, err := s.store.ListDebtPayments(c, userID)
	if err != nil {
		internalServerError(c, err)
		return
	}
	responses := make([]debtResponse, len(debts))
	for i, debt := range debts {
		responses[i] = toDebtResponse(debt.ID, debt.Creditor, debt.Amount, debt.Paid, debt.StartedOn, debt.DueOn, debt.Note, payments)
	}
	apiResponse(c, http.StatusOK, responses)
}

// POST /v1/finances/debts
func (s *Server) createDebt(c *gin.Context) {
	if _, ok := s.financeProfileOr409(c); !ok {
		return
	}
	var body debtBody
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequestError(c, err)
		return
	}
	userID := authUserID(c)
	find := func(clientID uuid.UUID) (db.Debt, error) {
		return s.store.DebtByClientID(c, db.DebtByClientIDParams{UserID: userID, ClientID: clientID})
	}
	// a debt made before may have repayments since: read it whole
	answerMade := func(debt db.Debt) { s.debtByID(c, http.StatusCreated, debt.ID) }
	if answeredMade(c, body.ClientID, find, answerMade) {
		return
	}
	creditor, startedOn, dueOn, note, err := body.checked()
	if err != nil {
		badRequestError(c, err)
		return
	}
	debt, err := s.store.CreateDebt(c, db.CreateDebtParams{
		UserID: userID, Creditor: creditor, Amount: body.Amount,
		StartedOn: startedOn, DueOn: dueOn, Note: note, ClientID: nullClientID(body.ClientID),
	})
	if err != nil {
		if isUniqueViolation(err, "debts_client") && answeredMade(c, body.ClientID, find, answerMade) {
			return
		}
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusCreated, toDebtResponse(debt.ID, debt.Creditor, debt.Amount, 0, debt.StartedOn, debt.DueOn, debt.Note, nil))
}

// PUT /v1/finances/debts/:id: changed; its amount can't go under what was
// already repaid.
func (s *Server) updateDebt(c *gin.Context) {
	id, ok := pathID(c, "id", "Debt")
	if !ok {
		return
	}
	var body debtBody
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequestError(c, err)
		return
	}
	creditor, startedOn, dueOn, note, err := body.checked()
	if err != nil {
		badRequestError(c, err)
		return
	}
	userID := authUserID(c)
	current, err := s.store.GetDebt(c, db.GetDebtParams{ID: id, UserID: userID})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Debt")
			return
		}
		internalServerError(c, err)
		return
	}
	if body.Amount < current.Paid {
		badRequestError(c, fmt.Errorf("amount: not under what was repaid"))
		return
	}
	if _, err := s.store.UpdateDebt(c, db.UpdateDebtParams{
		ID: id, UserID: userID, Creditor: creditor, Amount: body.Amount,
		StartedOn: startedOn, DueOn: dueOn, Note: note,
	}); err != nil {
		internalServerError(c, err)
		return
	}
	s.debtByID(c, http.StatusOK, id)
}

// DELETE /v1/finances/debts/:id: the debt and its repayments.
func (s *Server) deleteDebt(c *gin.Context) {
	id, ok := pathID(c, "id", "Debt")
	if !ok {
		return
	}
	rows, err := s.store.DeleteDebt(c, db.DeleteDebtParams{ID: id, UserID: authUserID(c)})
	if err != nil {
		internalServerError(c, err)
		return
	}
	if rows == 0 {
		resourceNotFoundError(c, "Debt")
		return
	}
	c.Status(http.StatusNoContent)
}

// POST /v1/finances/debts/:id/payments: a repayment, at most what is left
// (400 PAYMENT_TOO_LARGE); answers the debt.
func (s *Server) addDebtPayment(c *gin.Context) {
	id, ok := pathID(c, "id", "Debt")
	if !ok {
		return
	}
	var body debtPaymentBody
	if err := c.ShouldBindJSON(&body); err != nil {
		badRequestError(c, err)
		return
	}
	if err := checkFinanceAmount("amount", body.Amount); err != nil {
		badRequestError(c, err)
		return
	}
	paidOn, err := time.Parse(time.DateOnly, body.PaidOn)
	if err != nil {
		badRequestError(c, fmt.Errorf("paid_on: YYYY-MM-DD"))
		return
	}
	userID := authUserID(c)
	if _, err := s.store.GetDebt(c, db.GetDebtParams{ID: id, UserID: userID}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "Debt")
			return
		}
		internalServerError(c, err)
		return
	}
	// sent again: the repayment is already counted, so it is not checked
	// against what is left (it would look too large)
	find := func(clientID uuid.UUID) (db.DebtPayment, error) {
		return s.store.DebtPaymentByClientID(c, db.DebtPaymentByClientIDParams{DebtID: id, UserID: userID, ClientID: clientID})
	}
	answer := func(db.DebtPayment) { s.debtByID(c, http.StatusCreated, id) }
	if answeredMade(c, body.ClientID, find, answer) {
		return
	}
	if _, err := s.store.AddDebtPaymentTx(c, db.AddDebtPaymentParams{
		DebtID: id, UserID: userID, Amount: body.Amount, PaidOn: paidOn, ClientID: nullClientID(body.ClientID),
	}); err != nil {
		if isUniqueViolation(err, "debt_payments_client") && answeredMade(c, body.ClientID, find, answer) {
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusBadRequest, NewErrorResponse(http.StatusBadRequest, "PAYMENT_TOO_LARGE",
				fmt.Errorf("more than what is left of the debt")))
			return
		}
		internalServerError(c, err)
		return
	}
	s.debtByID(c, http.StatusCreated, id)
}

// DELETE /v1/finances/debts/:id/payments/:paymentId: a repayment taken back
// (a settled debt opens again).
func (s *Server) deleteDebtPayment(c *gin.Context) {
	id, ok := pathID(c, "id", "Debt")
	if !ok {
		return
	}
	paymentID, ok := pathID(c, "paymentId", "Payment")
	if !ok {
		return
	}
	rows, err := s.store.DeleteDebtPayment(c, db.DeleteDebtPaymentParams{PaymentID: paymentID, DebtID: id, UserID: authUserID(c)})
	if err != nil {
		internalServerError(c, err)
		return
	}
	if rows == 0 {
		resourceNotFoundError(c, "Payment")
		return
	}
	c.Status(http.StatusNoContent)
}
