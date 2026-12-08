-- The Premium bought in the App Store or Google Play, as RevenueCat's
-- webhook tells it: one row per RevenueCat customer (app_user_id, "12" for
-- the account 12; "12-dev-<time>" for the dev app, on the staging only).
CREATE TABLE store_premium (
    app_user_id         text PRIMARY KEY,
    -- the account it belongs to; NULL when RevenueCat moved it to a customer
    -- that is no account of ours (TRANSFER)
    user_id             bigint REFERENCES users (id) ON DELETE CASCADE,
    -- APP_STORE, PLAY_STORE, TEST_STORE…
    store               text        NOT NULL,
    -- PRODUCTION or SANDBOX
    environment         text        NOT NULL,
    -- the subscription (monthly, six months, yearly), NULL without one
    product_id          text,
    -- NORMAL, TRIAL or INTRO
    period_type         text        NOT NULL DEFAULT 'NORMAL',
    -- the end of the subscription (of the grace period after a billing issue)
    expires_at          timestamptz,
    -- bought for life (NON_RENEWING_PURCHASE without an end), NULL otherwise
    lifetime_product_id text,
    will_renew          boolean     NOT NULL DEFAULT false,
    billing_issue_at    timestamptz,
    -- the time of the last event applied: an older one, come late, is not
    last_event_at       timestamptz NOT NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX store_premium_user_idx ON store_premium (user_id);

-- Every event received, once (RevenueCat sends one again until it gets a
-- 200): its id makes the webhook idempotent. Only what the server reads, not
-- the whole event (it can carry the member's attributes).
CREATE TABLE revenuecat_events (
    id          text PRIMARY KEY,
    type        text        NOT NULL,
    app_user_id text        NOT NULL DEFAULT '',
    user_id     bigint REFERENCES users (id) ON DELETE SET NULL,
    environment text        NOT NULL DEFAULT '',
    store       text        NOT NULL DEFAULT '',
    product_id  text        NOT NULL DEFAULT '',
    event_at    timestamptz NOT NULL,
    -- applied, stale, other_environment, unknown_customer, ignored
    outcome     text        NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX revenuecat_events_user_idx ON revenuecat_events (user_id);
