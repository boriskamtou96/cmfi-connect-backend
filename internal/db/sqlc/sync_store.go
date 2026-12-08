package db

import (
	"context"
	"errors"
)

// ErrSyncFull: the member already keeps as many items as they may.
var ErrSyncFull = errors.New("too many synchronised items")

// PushSyncItemsTx keeps [items] (the latest change of each wins), one push
// at a time for a member, and refuses the whole push when it would take them
// over [limit] items. Gives how many items were kept (newer than the server's).
func (s *SQLStore) PushSyncItemsTx(ctx context.Context, userID int64, items []PushSyncItemParams, limit int64) (int64, error) {
	var kept int64
	err := s.execTx(ctx, func(q *Queries) error {
		if err := q.LockSyncItems(ctx, userID); err != nil {
			return err
		}
		for _, item := range items {
			item.UserID = userID
			rows, err := q.PushSyncItem(ctx, item)
			if err != nil {
				return err
			}
			kept += rows
		}
		count, err := q.CountSyncItems(ctx, userID)
		if err != nil {
			return err
		}
		if count > limit {
			return ErrSyncFull
		}
		return nil
	})
	return kept, err
}
