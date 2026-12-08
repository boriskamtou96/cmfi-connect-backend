package db

import (
	"context"
	"errors"
	"slices"
)

// ErrDuplicateEvent: the RevenueCat event was already received.
var ErrDuplicateEvent = errors.New("event already received")

// RevenueCatEventTx applies one RevenueCat event: [customers] (the
// app_user_ids it names) are locked, [apply] changes their Premium and gives
// the event to keep. When the event was already received, nothing of [apply]
// stays and ErrDuplicateEvent is returned.
func (s *SQLStore) RevenueCatEventTx(ctx context.Context, customers []string, apply func(q *Queries) (CreateRevenueCatEventParams, error)) error {
	// always in the same order: two events can't wait for each other
	locked := slices.Compact(slices.Sorted(slices.Values(customers)))
	return s.execTx(ctx, func(q *Queries) error {
		for _, customer := range locked {
			if customer == "" {
				continue
			}
			if err := q.LockStoreCustomer(ctx, customer); err != nil {
				return err
			}
		}
		event, err := apply(q)
		if err != nil {
			return err
		}
		kept, err := q.CreateRevenueCatEvent(ctx, event)
		if err != nil {
			return err
		}
		if kept == 0 {
			return ErrDuplicateEvent
		}
		return nil
	})
}
