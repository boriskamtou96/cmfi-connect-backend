-- name: LockStoreCustomer :exec
-- One event at a time per RevenueCat customer, until the transaction ends.
SELECT pg_advisory_xact_lock(hashtext('revenuecat:' || @app_user_id::text));

-- name: GetStorePremium :one
SELECT *
FROM store_premium
WHERE app_user_id = $1;

-- name: SaveStorePremium :exec
INSERT INTO store_premium (app_user_id, user_id, store, environment, product_id, period_type,
                           expires_at, lifetime_product_id, will_renew, billing_issue_at, last_event_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (app_user_id) DO UPDATE
SET user_id             = EXCLUDED.user_id,
    store               = EXCLUDED.store,
    environment         = EXCLUDED.environment,
    product_id          = EXCLUDED.product_id,
    period_type         = EXCLUDED.period_type,
    expires_at          = EXCLUDED.expires_at,
    lifetime_product_id = EXCLUDED.lifetime_product_id,
    will_renew          = EXCLUDED.will_renew,
    billing_issue_at    = EXCLUDED.billing_issue_at,
    last_event_at       = EXCLUDED.last_event_at,
    updated_at          = now();

-- name: DeleteStorePremium :exec
DELETE FROM store_premium
WHERE app_user_id = $1;

-- name: ListUserStorePremium :many
-- What a member bought in the stores, for life first, then the latest end.
SELECT *
FROM store_premium
WHERE user_id = $1
ORDER BY (lifetime_product_id IS NOT NULL) DESC, expires_at DESC NULLS LAST;

-- name: AccountExists :one
SELECT EXISTS (SELECT 1 FROM users WHERE id = $1);

-- name: CreateRevenueCatEvent :execrows
-- 0 when the event was already received.
INSERT INTO revenuecat_events (id, type, app_user_id, user_id, environment, store, product_id, event_at, outcome)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (id) DO NOTHING;

-- name: CountStorePremium :one
-- The members who have Premium from a store now, for the admin stats.
SELECT COUNT(DISTINCT user_id) FILTER (WHERE lifetime_product_id IS NOT NULL OR expires_at > now())::bigint AS active,
       COUNT(DISTINCT user_id) FILTER (WHERE lifetime_product_id IS NOT NULL)::bigint AS lifetime,
       COUNT(DISTINCT user_id) FILTER (WHERE expires_at > now() AND period_type = 'TRIAL')::bigint AS trial,
       COUNT(DISTINCT user_id) FILTER (WHERE expires_at > now() AND will_renew)::bigint AS renewing,
       COUNT(DISTINCT user_id) FILTER (WHERE expires_at > now() AND billing_issue_at IS NOT NULL)::bigint AS billing_issue,
       COUNT(DISTINCT user_id) FILTER (WHERE store = 'APP_STORE' AND (lifetime_product_id IS NOT NULL OR expires_at > now()))::bigint AS app_store,
       COUNT(DISTINCT user_id) FILTER (WHERE store = 'PLAY_STORE' AND (lifetime_product_id IS NOT NULL OR expires_at > now()))::bigint AS play_store
FROM store_premium
WHERE user_id IS NOT NULL;
