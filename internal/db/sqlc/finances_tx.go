package db

import (
	"context"
	"database/sql"
	"time"
)

// AddDebtPaymentTx adds a repayment, only when it doesn't exceed what is
// left (sql.ErrNoRows otherwise). The debt is locked first, so the check runs
// after any repayment made at the same time is committed: two at once can't
// overpay it (in one statement, the sum would be read before the lock).
func (s *SQLStore) AddDebtPaymentTx(ctx context.Context, arg AddDebtPaymentParams) (DebtPayment, error) {
	var payment DebtPayment
	err := s.execTx(ctx, func(q *Queries) error {
		if _, err := q.LockDebt(ctx, LockDebtParams{DebtID: arg.DebtID, UserID: arg.UserID}); err != nil {
			return err
		}
		var err error
		payment, err = q.AddDebtPayment(ctx, arg)
		return err
	})
	return payment, err
}

// CreateFinanceEnvelopeTx creates an envelope. With a share, the months
// before [month] (the 1st of the current one) keep that nothing was planned
// for it: only [month] and the next ones follow the share.
func (s *SQLStore) CreateFinanceEnvelopeTx(ctx context.Context, arg CreateFinanceEnvelopeParams, month time.Time) (FinanceEnvelope, error) {
	var envelope FinanceEnvelope
	err := s.execTx(ctx, func(q *Queries) error {
		var err error
		if envelope, err = q.CreateFinanceEnvelope(ctx, arg); err != nil {
			return err
		}
		if !arg.SharePercent.Valid && !arg.ShareAmount.Valid {
			return nil
		}
		return q.FreezeEnvelopeBudgets(ctx, FreezeEnvelopeBudgetsParams{
			EnvelopeID: envelope.ID, UserID: arg.UserID, LastMonth: month.AddDate(0, -1, 0),
		})
	})
	return envelope, err
}

// UpdateFinanceEnvelopeTx changes an envelope in use (sql.ErrNoRows when it
// isn't one of the member's). When its share changes, the past doesn't move:
// the months before [month] (the 1st of the current one) keep, as amounts,
// what they had planned. A share given or changed then decides from [month]
// on, whatever was typed or copied there; a share taken away leaves [month]
// its amount too, and the envelope is planned by hand from there.
func (s *SQLStore) UpdateFinanceEnvelopeTx(ctx context.Context, arg UpdateFinanceEnvelopeParams, month time.Time) (FinanceEnvelope, error) {
	var envelope FinanceEnvelope
	err := s.execTx(ctx, func(q *Queries) error {
		current, err := q.LockFinanceEnvelope(ctx, LockFinanceEnvelopeParams{ID: arg.ID, UserID: arg.UserID})
		if err != nil {
			return err
		}
		if current.SharePercent != arg.SharePercent || current.ShareAmount != arg.ShareAmount {
			hadShare := current.SharePercent.Valid || current.ShareAmount.Valid
			hasShare := arg.SharePercent.Valid || arg.ShareAmount.Valid
			last := month.AddDate(0, -1, 0)
			if !hasShare {
				last = month
			}
			if !hadShare {
				// by hand until now: the months never opened take the budget
				// they would have copied, one after the other
				first, err := q.FirstFinanceBudgetMonth(ctx, arg.UserID)
				if err != nil {
					return err
				}
				for m := first; !m.After(last); m = m.AddDate(0, 1, 0) {
					if err := q.CopyFinanceBudgets(ctx, CopyFinanceBudgetsParams{Month: m, UserID: arg.UserID}); err != nil {
						return err
					}
				}
			}
			if err := q.FreezeEnvelopeBudgets(ctx, FreezeEnvelopeBudgetsParams{
				EnvelopeID: arg.ID, UserID: arg.UserID, LastMonth: last,
				ShareAmount:  current.ShareAmount,
				SharePercent: sql.NullInt64{Int64: int64(current.SharePercent.Int16), Valid: current.SharePercent.Valid},
			}); err != nil {
				return err
			}
			if hasShare {
				if err := q.ClearEnvelopeBudgetsFrom(ctx, ClearEnvelopeBudgetsFromParams{EnvelopeID: arg.ID, FromMonth: month}); err != nil {
					return err
				}
			}
		}
		envelope, err = q.UpdateFinanceEnvelope(ctx, arg)
		return err
	})
	return envelope, err
}
