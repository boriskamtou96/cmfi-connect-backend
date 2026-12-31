-- ----- the queue of the automatic emails -----

-- name: QueueEmail :execrows
-- 0 when this email was already queued ([dedupe_key]).
INSERT INTO emails (user_id, kind, data, dedupe_key, priority, send_after)
VALUES (@user_id, @kind, @data, @dedupe_key, @priority, @send_after)
ON CONFLICT (dedupe_key) DO NOTHING;

-- name: ListEmailsToSend :many
-- The most urgent first, then the oldest.
SELECT *
FROM emails
WHERE status = 'pending' AND send_after <= now()
ORDER BY priority, id
LIMIT @lim;

-- name: GetEmailByKey :one
SELECT *
FROM emails
WHERE dedupe_key = $1;

-- name: StartEmailTry :one
-- Counted before it leaves: a crash never loses the count of the tries.
UPDATE emails
SET attempts = attempts + 1,
    first_try_at = COALESCE(first_try_at, now())
WHERE id = $1
RETURNING *;

-- name: UndoEmailTry :exec
-- Brevo takes nothing for now: this try doesn't count.
UPDATE emails
SET attempts = attempts - 1,
    first_try_at = CASE WHEN attempts > 1 THEN first_try_at END
WHERE id = $1;

-- name: MarkEmailSent :exec
UPDATE emails
SET status = 'sent', sent_at = now(), message_id = @message_id, error = ''
WHERE id = @id;

-- name: CloseEmail :exec
-- Not sent, and never will be: skipped or failed, with the reason.
UPDATE emails
SET status = @status, error = @error
WHERE id = @id;

-- name: RetryEmail :exec
UPDATE emails
SET send_after = @send_after, error = @error
WHERE id = @id;

-- name: SetEmailOutcome :execrows
-- What Brevo's webhook tells of an email: delivered, bounced. A late
-- « delivered » never hides a refusal.
UPDATE emails
SET status = @status, error = @error
WHERE message_id = @message_id
  AND message_id <> ''
  AND (status = 'sent' OR (status = 'delivered' AND @status::text = 'bounced'));

-- name: CountEmailsSentSince :one
-- What left since [since], out of the 300 a day of the free plan. A batch
-- being prepared counts already.
SELECT (SELECT count(*) FROM emails WHERE emails.sent_at > @since)::int AS automatic,
       (SELECT COALESCE(sum(b.recipients), 0)
        FROM email_campaign_batches b
        WHERE b.status = 'preparing' OR (b.status = 'sent' AND b.sent_at > @since))::int AS campaigns;

-- name: CountPendingEmails :one
SELECT count(*)::int
FROM emails
WHERE status = 'pending' AND send_after <= now();

-- name: ListEmailKindStats :many
-- For the admins: what became of the automatic emails since [since].
SELECT kind,
       count(*) FILTER (WHERE sent_at IS NOT NULL)::int AS sent,
       count(*) FILTER (WHERE status = 'delivered')::int AS delivered,
       count(*) FILTER (WHERE status = 'bounced')::int AS bounced,
       count(*) FILTER (WHERE status = 'pending')::int AS pending
FROM emails
WHERE created_at > @since AND kind <> 'test'
GROUP BY kind
ORDER BY sent DESC, kind;

-- ----- who receives -----

-- name: GetEmailRecipient :one
-- The address of a member (the profile first), the language of the phone
-- used last (French without one), and whether something forbids an email.
SELECT u.id,
       u.username,
       COALESCE(NULLIF(p.first_name, ''), u.first_name)::text AS first_name,
       COALESCE(NULLIF(p.last_name, ''), u.last_name, '')::text AS last_name,
       lower(trim(COALESCE(NULLIF(trim(p.email), ''), u.email, '')))::text AS address,
       COALESCE((SELECT d.language FROM devices d WHERE d.user_id = u.id ORDER BY d.updated_at DESC, d.id DESC LIMIT 1), 'fr')::text AS language,
       COALESCE(pref.news, false)::boolean AS news,
       EXISTS (SELECT 1 FROM email_blocks b
               WHERE b.address = lower(trim(COALESCE(NULLIF(trim(p.email), ''), u.email, ''))))::boolean AS blocked
FROM users u
LEFT JOIN profiles p ON p.user_id = u.id
LEFT JOIN email_preferences pref ON pref.user_id = u.id
WHERE u.id = $1;

-- name: ListEmailSubscribers :many
-- The members a campaign may reach: they said yes, they have an address, and
-- it takes emails; one member per address. With the place of their profile,
-- for the filters.
SELECT DISTINCT ON (lower(trim(COALESCE(NULLIF(trim(p.email), ''), u.email, ''))))
       u.id,
       COALESCE(p.country, '')::text AS country,
       COALESCE(p.city, '')::text AS city,
       COALESCE(p.church, '')::text AS church,
       COALESCE(p.assembly, '')::text AS assembly
FROM email_preferences pref
JOIN users u ON u.id = pref.user_id
LEFT JOIN profiles p ON p.user_id = u.id
WHERE pref.news
  AND COALESCE(NULLIF(trim(p.email), ''), trim(u.email), '') <> ''
  AND NOT EXISTS (SELECT 1 FROM email_blocks b
                  WHERE b.address = lower(trim(COALESCE(NULLIF(trim(p.email), ''), u.email, ''))))
ORDER BY lower(trim(COALESCE(NULLIF(trim(p.email), ''), u.email, ''))), u.id;

-- name: CountEmailReach :one
-- For the admins: the members with an address, those who said yes, the
-- addresses that refuse the emails.
SELECT (SELECT count(*)
        FROM users u LEFT JOIN profiles p ON p.user_id = u.id
        WHERE COALESCE(NULLIF(trim(p.email), ''), trim(u.email), '') <> '')::int AS with_address,
       (SELECT count(*) FROM email_preferences WHERE news)::int AS said_yes,
       (SELECT count(*) FROM email_blocks)::int AS blocked;

-- name: GetEmailPreference :one
SELECT *
FROM email_preferences
WHERE user_id = $1;

-- name: SaveEmailPreference :exec
INSERT INTO email_preferences (user_id, news, source)
VALUES (@user_id, @news, @source)
ON CONFLICT (user_id) DO UPDATE
SET news = EXCLUDED.news,
    source = EXCLUDED.source,
    updated_at = now();

-- name: StopNewsOfAddress :exec
-- Unsubscribed in Brevo, or marked as spam: every account of this address.
UPDATE email_preferences
SET news = false, source = @source, updated_at = now()
WHERE news
  AND user_id IN (SELECT u.id
                  FROM users u LEFT JOIN profiles p ON p.user_id = u.id
                  WHERE lower(trim(COALESCE(NULLIF(trim(p.email), ''), u.email, ''))) = @address::text);

-- name: BlockEmailAddress :exec
INSERT INTO email_blocks (address, user_id, reason)
SELECT @address::text, u.id, @reason::text
FROM users u LEFT JOIN profiles p ON p.user_id = u.id
WHERE lower(trim(COALESCE(NULLIF(trim(p.email), ''), u.email, ''))) = @address::text
ORDER BY u.id
LIMIT 1
ON CONFLICT (address) DO UPDATE SET reason = EXCLUDED.reason;

-- ----- what is left to tell Brevo about an address -----

-- name: SaveEmailContactChange :exec
-- The last word wins, except over a deletion.
INSERT INTO email_contact_changes (address, change)
VALUES (@address, @change)
ON CONFLICT (address) DO UPDATE
SET change = EXCLUDED.change, created_at = now()
WHERE email_contact_changes.change <> 'delete' OR EXCLUDED.change = 'allow';

-- name: ListEmailContactChanges :many
SELECT *
FROM email_contact_changes
ORDER BY created_at
LIMIT 50;

-- name: DeleteEmailContactChange :exec
-- Told; unless it changed meanwhile.
DELETE FROM email_contact_changes
WHERE address = @address AND change = @change;

-- ----- the reminder before the end of Premium -----

-- name: ListEndingPremiums :many
-- The Premium bought on the website that ends before [before], with nothing
-- after it: no renewal, no gift, nothing from a store.
SELECT p.user_id::bigint AS user_id, max(p.premium_until)::timestamptz AS until
FROM payments p
WHERE p.purpose = 'premium'
  AND p.status = 'completed'
  AND p.settled_at IS NOT NULL
  AND p.user_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM premium_renewals r WHERE r.user_id = p.user_id)
GROUP BY p.user_id
HAVING bool_and(p.premium_until IS NOT NULL)
   AND max(p.premium_until) > now()
   AND max(p.premium_until) <= @before::timestamptz
   AND NOT EXISTS (SELECT 1 FROM premium_gifts g
                   WHERE g.user_id = p.user_id AND g.until > max(p.premium_until))
   AND NOT EXISTS (SELECT 1 FROM store_premium s
                   WHERE s.user_id = p.user_id
                     AND (s.lifetime_product_id IS NOT NULL OR s.expires_at > max(p.premium_until)));

-- ----- the campaigns -----

-- name: CreateEmailCampaign :one
INSERT INTO email_campaigns (
    subject, preview, title, body, button_label, button_url, image_id, language, audience, author_id,
    template, event_id, teaching_ids, event_ids
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING *;

-- name: UpdateEmailCampaign :one
-- A draft only.
UPDATE email_campaigns
SET subject = @subject, preview = @preview, title = @title, body = @body,
    button_label = @button_label, button_url = @button_url, image_id = @image_id,
    language = @language, audience = @audience,
    template = @template, event_id = @event_id, teaching_ids = @teaching_ids, event_ids = @event_ids,
    updated_at = now()
WHERE id = @id AND status = 'draft'
RETURNING *;

-- name: DeleteEmailCampaign :execrows
DELETE FROM email_campaigns
WHERE id = $1 AND status = 'draft';

-- name: GetEmailCampaign :one
SELECT *
FROM email_campaigns
WHERE id = $1;

-- name: ListEmailCampaigns :many
-- The drafts first, then the latest sent; or the only campaign [only_id].
-- With who wrote it, the members still waiting for it, and why its last
-- batch couldn't leave.
SELECT sqlc.embed(c),
       COALESCE(concat_ws(' ', u.first_name, u.last_name), '')::text AS author,
       (SELECT count(*) FROM email_campaign_recipients r
        WHERE r.campaign_id = c.id AND r.status = 'pending')::int AS pending,
       COALESCE((SELECT b.error FROM email_campaign_batches b
                 WHERE b.campaign_id = c.id ORDER BY b.id DESC LIMIT 1), '')::text AS problem
FROM email_campaigns c
LEFT JOIN users u ON u.id = c.author_id
WHERE @only_id::bigint = 0 OR c.id = @only_id
ORDER BY (c.status = 'draft') DESC, COALESCE(c.started_at, c.updated_at) DESC, c.id DESC
LIMIT @lim OFFSET @off;

-- name: CountEmailCampaigns :one
SELECT count(*)
FROM email_campaigns;

-- name: ListEmailCampaignFigures :many
-- What became of each campaign, all its batches together.
SELECT b.campaign_id,
       COALESCE(sum(b.recipients) FILTER (WHERE b.status = 'sent'), 0)::int AS sent,
       COALESCE(sum(b.delivered), 0)::int AS delivered,
       COALESCE(sum(b.opened), 0)::int AS opened,
       COALESCE(sum(b.clicked), 0)::int AS clicked,
       COALESCE(sum(b.unsubscribed), 0)::int AS unsubscribed,
       COALESCE(sum(b.bounced), 0)::int AS bounced,
       COALESCE(sum(b.complaints), 0)::int AS complaints
FROM email_campaign_batches b
WHERE b.campaign_id = ANY(@campaign_ids::bigint[])
GROUP BY b.campaign_id;

-- name: StartEmailCampaign :one
-- The draft becomes a sending, to [user_ids]. Asked twice at once, the
-- second one breaks the primary key of the recipients, or finds no draft.
WITH added AS (
    INSERT INTO email_campaign_recipients (campaign_id, user_id)
    SELECT c.id, chosen.user_id
    FROM email_campaigns c, unnest(@user_ids::bigint[]) AS chosen(user_id)
    WHERE c.id = @id AND c.status = 'draft'
)
UPDATE email_campaigns
SET status = 'sending', recipients_count = cardinality(@user_ids::bigint[]),
    started_at = now(), updated_at = now()
WHERE email_campaigns.id = @id AND email_campaigns.status = 'draft'
RETURNING *;

-- name: CancelEmailCampaign :one
-- What left has left; the rest doesn't.
UPDATE email_campaigns
SET status = 'cancelled', finished_at = now(), updated_at = now()
WHERE id = @id AND status = 'sending'
RETURNING *;

-- name: FinishEmailCampaign :exec
UPDATE email_campaigns
SET status = 'sent', finished_at = now(), updated_at = now()
WHERE id = @id AND status = 'sending';

-- name: ListSendingEmailCampaigns :many
SELECT *
FROM email_campaigns
WHERE status = 'sending'
ORDER BY started_at, id;

-- name: CountEmailCampaignRecipients :one
SELECT count(*) FILTER (WHERE status = 'pending')::int AS pending,
       count(*) FILTER (WHERE status = 'skipped')::int AS skipped
FROM email_campaign_recipients
WHERE campaign_id = $1;

-- name: ListPendingCampaignRecipients :many
SELECT user_id
FROM email_campaign_recipients
WHERE campaign_id = @campaign_id AND status = 'pending'
ORDER BY user_id
LIMIT @lim;

-- name: SetCampaignRecipient :exec
UPDATE email_campaign_recipients
SET status = @status, batch_id = @batch_id
WHERE campaign_id = @campaign_id AND user_id = @user_id;

-- name: ReleaseBatchRecipients :exec
-- A batch that couldn't leave: its members wait for the next one.
UPDATE email_campaign_recipients
SET status = 'pending', batch_id = NULL
WHERE batch_id = @batch_id AND status = 'added';

-- name: CreateEmailCampaignBatch :one
INSERT INTO email_campaign_batches (campaign_id, recipients, brevo_list_id)
VALUES (@campaign_id, @recipients, @brevo_list_id)
RETURNING *;

-- name: SetBatchBrevoCampaign :exec
UPDATE email_campaign_batches
SET brevo_campaign_id = @brevo_campaign_id, recipients = @recipients
WHERE id = @id;

-- name: CloseEmailCampaignBatch :exec
UPDATE email_campaign_batches
SET status = @status, error = @error,
    sent_at = CASE WHEN @status::text = 'sent' THEN now() END
WHERE id = @id;

-- name: ListUnfinishedBatches :many
-- Cut by a restart of the server.
SELECT *
FROM email_campaign_batches
WHERE status = 'preparing'
ORDER BY id;

-- name: ListBatchesToRefresh :many
-- The figures move for a few days: read again every hour, for a week.
SELECT *
FROM email_campaign_batches
WHERE status = 'sent'
  AND sent_at > now() - interval '8 days'
  AND (stats_at IS NULL OR stats_at < now() - interval '1 hour')
ORDER BY stats_at NULLS FIRST
LIMIT 10;

-- name: SaveBatchStats :exec
UPDATE email_campaign_batches
SET delivered = @delivered, opened = @opened, clicked = @clicked, unsubscribed = @unsubscribed,
    bounced = @bounced, complaints = @complaints, stats_at = now()
WHERE id = @id;

-- name: ListOldBatchLists :many
-- The lists of the batches sent more than a week ago (Brevo takes 300).
SELECT *
FROM email_campaign_batches
WHERE brevo_list_id <> 0
  AND status <> 'preparing'
  AND created_at < now() - interval '8 days'
ORDER BY id
LIMIT 5;

-- name: ForgetBatchList :exec
UPDATE email_campaign_batches
SET brevo_list_id = 0
WHERE id = $1;
