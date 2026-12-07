package db

import "context"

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
