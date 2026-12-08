-- name: LockSyncItems :exec
-- Run first in the transaction of a push: one push at a time for a member,
-- so their seq grow in the order the changes are committed (a phone reading
-- on from a seq never misses one committed later with a smaller seq).
-- (Two members sharing a lock only wait for each other.)
SELECT pg_advisory_xact_lock(hashtext('sync_items'), (sqlc.arg(user_id)::bigint % 2147483647)::int);

-- name: PushSyncItem :execrows
-- Keeps the item when it is new or newer than the one kept: the latest change
-- wins, the server's at the same time (0 rows: the server's was kept).
INSERT INTO sync_items (user_id, collection, key, data, updated_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id, collection, key) DO UPDATE
SET data = EXCLUDED.data,
    updated_at = EXCLUDED.updated_at,
    seq = nextval('sync_seq')
WHERE sync_items.updated_at < EXCLUDED.updated_at;

-- name: CountSyncItems :one
SELECT COUNT(*) FROM sync_items
WHERE user_id = $1;

-- name: ListSyncItemsAfter :many
-- The member's items changed after [seq], deletions included, in order.
SELECT * FROM sync_items
WHERE user_id = sqlc.arg(user_id) AND seq > sqlc.arg(seq)
ORDER BY seq
LIMIT sqlc.arg(size);
